import Engine.Contracts
import Engine.Proofs.R12a2.WorkReplyTransport
import Engine.Proofs.R12a2.ParentReplyTransport
import Engine.Proofs.Outbox.Progress
import Engine.Proofs.Outbox.GrantHeld
import Engine.Proofs.R9.R9C

namespace Engine.V7.Contracts.Proofs.R12a2.ReplyTransport

open Engine.V6 TimedFleet RuleRunner

private theorem mailEdge {rules : Rules} (r : Runner rules) (n : Nat) :
    (r.sender (n + 1) = r.sender n) ∨ ∃ action, r.senderEvent n = some action ∧
      SenderStep (r.state n) (r.sender n) (r.owner n) action (r.sender (n + 1)) := by
  cases tagged : r.senderEvent n with
  | none =>
    have edge := r.valid n
    rw [tagged] at edge
    exact .inl edge.2.1
  | some action => exact .inr ⟨action, rfl, ((r.senderMoveAt n action).mp tagged).2.2⟩

private theorem receiptWrite {s : RuleRunner.State} {before after p action}
    (edge : SenderStep s before p action after) (req : RequestRef) :
    after.reply req = before.reply req ∨
      (action = .receive req ∧ before.reply req = none ∧ after.reply req ≠ none) := by
  cases edge <;> try exact .inl rfl
  simp only [put]
  split
  · rename_i same
    subst req
    exact .inr ⟨rfl, by assumption, by simp⟩
  · exact .inl rfl

private theorem nonWorkReceipt {rules : Rules} (r : Runner rules) (n : Nat) (req : RequestRef)
    (nonWork : ∀ id, req ≠ .work id) :
    ActualSenderReceipt r n req =
      if r.senderEvent n = some (.receive req) then (r.sender (n + 1)).reply req else none := by
  cases req with
  | work id => exact (nonWork id rfl).elim
  | grant _ | terminal _ | parent _ => rfl

private theorem noMailboxReceipt {rules : Rules} (r : Runner rules) (boot : Boots r)
    (req : RequestRef) (nonWork : ∀ id, req ≠ .work id) (n : Nat)
    (noneBefore : ∀ j < n, ActualSenderReceipt r j req = none) : (r.sender n).reply req = none := by
  induction n with
  | zero => rw [boot.2.2.2.2.1]
  | succ n ih =>
    have blank := ih (fun j early => noneBefore j (by omega))
    rcases mailEdge r n with same | ⟨action, tag, move⟩
    · rw [same, blank]
    · rcases receiptWrite move req with frame | ⟨rfl, _, accepted⟩
      · exact frame.trans blank
      · have noneAt := noneBefore n (Nat.lt_succ_self _)
        rw [nonWorkReceipt r n req nonWork, ite_eq_left tag] at noneAt
        exact (accepted noneAt).elim

private theorem mailboxReceiptPersists {rules : Rules} (r : Runner rules) (req : RequestRef)
    (n : Nat) (reply : ReplyPayload) (received : (r.sender n).reply req = some reply) :
    ∀ m ≥ n, (r.sender m).reply req = some reply := by
  intro m later
  obtain ⟨j, rfl⟩ := Nat.exists_eq_add_of_le later
  induction j with
  | zero => exact received
  | succ j prior =>
    have old := prior (Nat.le_add_right ..)
    rcases mailEdge r (n + j) with same | ⟨_, _, move⟩
    · exact (congrArg (fun x : SenderState => x.reply req) same).trans old
    · rcases receiptWrite move req with frame | ⟨_, blank, _⟩
      · exact frame.trans old
      · rw [old] at blank; cases blank

private theorem expirationWrite {s : RuleRunner.State} {before after p action}
    (edge : SenderStep s before p action after) (req : RequestRef)
    (expired : after.expired req = some ()) :
    before.expired req = some () ∨ action = .lose req ∨ action = .silence req := by
  cases edge <;> try exact .inl expired
  all_goals
    simp only [put] at expired
    split at expired
    · rename_i same
      subst req
      first | exact .inr (.inl rfl) | exact .inr (.inr rfl) | cases expired
    · exact .inl expired

private theorem expirationOrigin {rules : Rules} (r : Runner rules) (boot : Boots r)
    (req : RequestRef) (n : Nat) (expired : (r.sender n).expired req = some ()) :
    ∃ j < n, r.senderEvent j = some (.lose req) ∨ r.senderEvent j = some (.silence req) := by
  induction n with
  | zero => rw [boot.2.2.2.2.1] at expired; cases expired
  | succ n ih =>
    rcases mailEdge r n with same | ⟨action, tag, move⟩
    · rw [same] at expired
      obtain ⟨j, early, label⟩ := ih expired
      exact ⟨j, by omega, label⟩
    · rcases expirationWrite move req expired with old | label | label
      · obtain ⟨j, early, observed⟩ := ih old
        exact ⟨j, by omega, observed⟩
      · exact ⟨n, Nat.lt_succ_self _, .inl (label ▸ tag)⟩
      · exact ⟨n, Nat.lt_succ_self _, .inr (label ▸ tag)⟩

private theorem receivedPayload {s : RuleRunner.State} {before after p req}
    (step : SenderStep s before p (.receive req) after) :
    ∃ reply, after.reply req = some reply := by
  cases step with
  | receive _ reply => exact ⟨reply, by simp [put]⟩

private theorem senderActionNotWork {s : RuleRunner.State} {before after p action}
    (step : SenderStep s before p action after) :
    match action with
    | .offer req | .arrive req | .lose req | .silence req | .receive req | .retry req =>
      ∀ id, req ≠ .work id := by
  cases step <;> assumption

private theorem senderRetryHistory {rules : Rules} (r : Runner rules) (boot : Boots r)
    (n : Nat) (req : RequestRef) (retry : r.senderEvent n = some (.retry req)) :
    (∃ j < n, r.senderEvent j = some (.lose req) ∨ r.senderEvent j = some (.silence req)) ∧
      ∀ j ≤ n, ActualSenderReceipt r j req = none := by
  have move := ((r.senderMoveAt n (.retry req)).mp retry).2.2
  have history := move.retryRequiresExpiration
  have nonWork := senderActionNotWork move
  refine ⟨expirationOrigin r boot req n history.2.2.2.1, ?_⟩
  intro j before
  rw [nonWorkReceipt r j req nonWork]
  apply ite_eq_right
  intro got
  by_cases same : j = n
  · subst j; rw [retry] at got; cases got
  · have accepted := ((r.senderMoveAt j (.receive req)).mp got).2.2
    obtain ⟨reply, saved⟩ := receivedPayload accepted
    have paper := mailboxReceiptPersists r req (j + 1) reply saved n (by omega)
    rw [history.2.2.1] at paper
    cases paper

private theorem senderQuiet (r : Runner Original) (limits : Limits) (n : Nat)
    (configured : (r.state n).native.limits = some limits) :
    ∃ m ≥ n, (r.state m).native.pendingInput = none ∧ r.sender m = r.sender n := by
  cases pending : (r.state n).native.pendingInput with
  | none => exact ⟨n, Nat.le_refl _, pending, rfl⟩
  | some input =>
    have handles := r.originalHandlesBuffered n configured pending
    have noMail : r.senderEvent n = none := by
      cases h : r.senderEvent n with
      | none => rfl
      | some action =>
        rw [((r.senderMoveAt n action).mp h).1] at handles
        cases input <;> simp [NativeUrgency.handles] at handles
    have valid := r.valid n
    rw [noMail] at valid
    refine ⟨n + 1, Nat.le_succ _, ?_, valid.2.1⟩
    have clears {s t : RuleRunner.State} {p e buffer}
        (edge : RuleRunner.Step Original s p e t) (h : NativeUrgency.handles buffer e) :
        t.native.pendingInput = none := by
      cases buffer with
      | ready id => rcases h with rfl | rfl | rfl <;> cases edge <;> rfl
      | stopFeed stop => change e = .applyStop stop at h; subst e; cases edge; rfl
    exact clears (by simpa only [ite_self] using valid.1) handles

private theorem senderPermitted (r : Runner Original) (m : Nat) (act : SenderAction)
    (quiet : (r.state m).native.pendingInput = none) :
    NativeUrgency.permits (r.policy m) (r.state m) (.sender act) := by
  simp only [Runner.policy, ite_self]
  exact .inr (.inl (by simp [Rules.allowsNormal, quiet]))

private theorem arrivingFrames {s : RuleRunner.State} {before after p req}
    (step : SenderStep s before p (.arrive req) after) :
    after.offered req = some () ∧ after.arrived req = some () := by
  cases step
  exact ⟨by assumption, by simp [put]⟩

private theorem offeringFrame {s : RuleRunner.State} {before after p req}
    (step : SenderStep s before p (.offer req) after) : after.offered req = some () := by
  cases step
  simp [put]


private theorem untilReceipt (r : Runner Original) (boot : Boots r) (fair : EnvoyService r)
    (limits : Limits) (configured : ∀ j, (r.state j).native.limits = some limits)
    (req : RequestRef) (nonWork : ∀ id, req ≠ .work id) (first cut : Nat) (_ordered : first ≤ cut)
    (noPrior : ∀ j < first, ActualSenderReceipt r j req = none)
    (recorded : ∀ j ≥ cut, RequestRecorded (r.state j) req)
    (durable : ∀ j ≥ cut, DurableReply (r.state j) req ≠ none) :
    ∃ j ≥ first, ∃ reply, ActualSenderReceipt r j req = some reply ∧
      DurableReply (r.state j) req = some reply := by
  apply Classical.byContradiction
  intro noneLater
  have blank (j : Nat) : ActualSenderReceipt r j req = none := by
    by_cases early : j < first
    · exact noPrior j early
    · cases seen : ActualSenderReceipt r j req with
      | none => rfl
      | some reply =>
        exact (noneLater ⟨j, by omega, reply, seen, ((actualNonWorkReceipt r j req reply nonWork).mp seen).2⟩).elim
  have fresh (j : Nat) := noMailboxReceipt r boot req nonWork j (fun k _ => blank k)
  have neverReceive (j : Nat) : r.senderEvent j ≠ some (.receive req) := by
    intro tag
    have move := ((r.senderMoveAt j (.receive req)).mp tag).2.2
    obtain ⟨reply, saved⟩ := receivedPayload move
    have h := blank j
    rw [nonWorkReceipt r j req nonWork, ite_eq_left tag, saved] at h
    cases h
  obtain ⟨offerService, arriveService, receiveService⟩ := fair.2.2.2 req
  have noArrivedTail : ∃ lower ≥ cut, ∀ j ≥ lower,
      ¬ ((r.sender j).offered req = some () ∧ (r.sender j).arrived req = some ()) := by
    apply Classical.byContradiction
    intro noTail
    obtain ⟨m, _, _, selected⟩ := receiveService cut (by
      intro k later
      have recurring : ∃ j ≥ k, (r.sender j).offered req = some () ∧ (r.sender j).arrived req = some () := by
        apply Classical.byContradiction
        intro absent
        exact noTail ⟨k, later, fun j after pair => absent ⟨j, after, pair⟩⟩
      obtain ⟨j, after, offered, arrived⟩ := recurring
      obtain ⟨m, next, quiet, mail⟩ := senderQuiet r limits j (configured j)
      cases response : DurableReply (r.state m) req with
      | none => exact (durable m (by omega) response).elim
      | some reply => exact ⟨m, by omega, _, .receive _ req reply nonWork (recorded m (by omega))
          response (fresh m) (mail.symm ▸ offered) (mail.symm ▸ arrived), senderPermitted r m _ quiet⟩)
    exact neverReceive m selected
  obtain ⟨lower, wider, noArrived⟩ := noArrivedTail
  have unofferedTail : ∃ last ≥ lower, ∀ j ≥ last, (r.sender j).offered req = none := by
    apply Classical.byContradiction
    intro noTail
    obtain ⟨m, after, _, selected⟩ := arriveService lower (by
      intro k later
      have recurring : ∃ j ≥ k, (r.sender j).offered req = some () := by
        apply Classical.byContradiction
        intro absent
        refine noTail ⟨k, later, fun j after => ?_⟩
        cases seen : (r.sender j).offered req with
        | none => rfl
        | some marker => cases marker; exact (absent ⟨j, after, seen⟩).elim
      obtain ⟨j, after, offered⟩ := recurring
      obtain ⟨m, next, quiet, mail⟩ := senderQuiet r limits j (configured j)
      rw [← mail] at offered
      have unarrived : (r.sender m).arrived req = none := by
        cases seen : (r.sender m).arrived req with
        | none => rfl
        | some marker => cases marker; exact (noArrived m (by omega) ⟨offered, seen⟩).elim
      exact ⟨m, by omega, _, .arrive _ req nonWork offered unarrived (fresh m), senderPermitted r m _ quiet⟩)
    exact noArrived (m + 1) (by omega) (arrivingFrames ((r.senderMoveAt m _).mp selected).2.2)
  obtain ⟨last, lastAfter, unoffered⟩ := unofferedTail
  obtain ⟨m, after, _, selected⟩ := offerService last (by
    intro k later
    obtain ⟨m, next, quiet, _⟩ := senderQuiet r limits k (configured k)
    exact ⟨m, by omega, _, .offer _ req nonWork (recorded m (by omega)) (durable m (by omega))
      (fresh m) (unoffered m (by omega)), senderPermitted r m _ quiet⟩)
  have offered := offeringFrame ((r.senderMoveAt m _).mp selected).2.2
  rw [unoffered (m + 1) (by omega)] at offered
  cases offered

private theorem grantEventuallyAnswered (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (fair : Temporal r)
    (configured : ∀ m, (r.state m).native.limits = some input.limits)
    (n id : Nat) (res : Admission.Reservation) (saved : (fleet (r.state n)).grants id = some res)
    (needs : res.route = .needsGrant) :
    ∃ cut ≥ n, ∀ m ≥ cut, DurableReply (r.state m) (.grant id) ≠ none := by
  suffices answered : ∃ cut ≥ n, ∃ reply, (fleet (r.state cut)).grantReplies id = some reply by
    obtain ⟨cut, later, reply, wrote⟩ := answered
    refine ⟨cut, later, fun m after => ?_⟩
    have visible := Outbox.grantReplyPersists r cut id reply wrote m after
    change ((fleet (r.state m)).grantReplies id).map ReplyPayload.grant ≠ none
    rw [visible]
    intro impossible; cases impossible
  cases known : (fleet (r.state n)).grantReplies id with
  | some reply => exact ⟨n, Nat.le_refl _, reply, known⟩
  | none =>
    obtain ⟨m, after, _, reply⟩ := Outbox.grantRepliesProgress r input boot causal fair.2.1 fair.1
      input.limits configured n id res saved needs known
    exact ⟨m + 1, by omega, _, reply⟩

private theorem terminalEventuallyAnswered (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (fair : Temporal r) (n id : Nat) (req : TerminalRequest)
    (saved : (fleet (r.state n)).finalRequests id = some req) :
    ∃ cut ≥ n, ∀ m ≥ cut, DurableReply (r.state m) (.terminal id) ≠ none := by
  suffices answered : ∃ cut ≥ n, ∃ reply, (fleet (r.state cut)).finalReplies id = some reply by
    obtain ⟨cut, later, reply, wrote⟩ := answered
    refine ⟨cut, later, fun m after => ?_⟩
    have visible := R9.terminalReplyPersists r cut id req reply
      (R9.terminalRequestPersists r n id req saved cut later) wrote m after
    change ((fleet (r.state m)).finalReplies id).map ReplyPayload.terminal ≠ none
    rw [visible]
    intro impossible; cases impossible
  cases known : (fleet (r.state n)).finalReplies id with
  | some reply => exact ⟨n, Nat.le_refl _, reply, known⟩
  | none =>
    obtain ⟨m, later, _, _, _, committed, refused⟩ :=
      (R9.certifiedR9C r input boot causal ⟨fair.2.1, fair.2.2.1⟩).2 n id req saved known
    by_cases ready : req.ready (world (r.state m))
    · exact ⟨m + 1, by omega, .committed, (committed ready).1⟩
    · exact ⟨m + 1, by omega, .refused, (refused ready).1⟩

private theorem parentEventuallyAnswered (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (fair : Temporal r) (n : Nat) (key : ParentDutyKey)
    (saved : RequestRecorded (r.state n) (.parent key)) :
    ∃ cut ≥ n, ∀ m ≥ cut, DurableReply (r.state m) (.parent key) ≠ none := by
  suffices answered : ∃ cut ≥ n, DurableReply (r.state cut) (.parent key) ≠ none by
    obtain ⟨cut, later, wrote⟩ := answered
    exact ⟨cut, later, fun m after => parentAnswerPersists r cut m after key wrote⟩
  by_cases pending : DurableReply (r.state n) (.parent key) = none
  · change (fleet (r.state n)).engine.pending key ≠ none at saved
    cases known : (fleet (r.state n)).engine.pending key with
    | none => exact (saved known).elim
    | some duty =>
      have unresolved : (fleet (r.state n)).engine.owed key = none ∧
          (fleet (r.state n)).engine.refused key = none := by
        change (match (fleet (r.state n)).engine.refused key with
          | some () => some ReplyPayload.parentRefused
          | none => ((fleet (r.state n)).engine.owed key).map ReplyPayload.parentCommitted) = none at pending
        cases refused : (fleet (r.state n)).engine.refused key with
        | some u => cases u; rw [refused] at pending; cases pending
        | none =>
          rw [refused] at pending
          cases owed : (fleet (r.state n)).engine.owed key with
          | none => exact ⟨rfl, rfl⟩
          | some reply => rw [owed] at pending; cases pending
      obtain ⟨m, later, answered⟩ :=
        R9.parentOutboxProgress r input boot causal fair.2.1 n key duty known unresolved.1 unresolved.2
      refine ⟨m + 1, by omega, ?_⟩
      change (match (fleet (r.state (m + 1))).engine.refused key with
        | some () => some ReplyPayload.parentRefused
        | none => ((fleet (r.state (m + 1))).engine.owed key).map ReplyPayload.parentCommitted) ≠ none
      rcases answered with owed | ⟨refused, _⟩
      · cases refusals : (fleet (r.state (m + 1))).engine.refused key with
        | some marker => cases marker; intro impossible; cases impossible
        | none => rw [owed]; intro impossible; cases impossible
      · rw [refused]; intro impossible; cases impossible
  · exact ⟨n, Nat.le_refl _, pending⟩

theorem certifiedAllReplyTransport : CertifiedOriginal Temporal AllReplyTransport := by
  intro r input boot causal fair
  have initial : (r.state 0).native.limits = some input.limits := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, initial⟩ := causal.1
    exact initial
  have configured (m : Nat) := (r.configurationIsImmutable m).trans initial
  refine ⟨?_, ?_, ?_⟩
  · intro n req reply receipt
    change ActualSenderReceipt r n req = some reply at receipt
    by_cases work : ∃ id, req = .work id
    · obtain ⟨id, rfl⟩ := work
      exact workReceiptCorrect r boot n id reply receipt
    · exact ((actualNonWorkReceipt r n req reply (fun id ident => work ⟨id, ident⟩)).mp receipt).2
  · intro n req retry
    rcases retry with ⟨id, rfl, selected⟩ | tagged
    · obtain ⟨⟨m, earlier, lost | silence⟩, blank⟩ := workRetryHistory r boot n id selected
      · exact ⟨m, earlier, .inl (.inr ⟨id, rfl, lost⟩), blank⟩
      · exact ⟨m, earlier, .inr (.inr ⟨id, rfl, silence⟩), blank⟩
    · obtain ⟨⟨m, earlier, lost | silence⟩, blank⟩ := senderRetryHistory r boot n req tagged
      · exact ⟨m, earlier, .inl (.inl lost), blank⟩
      · exact ⟨m, earlier, .inr (.inl silence), blank⟩
  · intro n req trigger recorded noPrior
    have receiveLater (cut : Nat) (after : n ≤ cut) (nonWork : ∀ id, req ≠ .work id)
        (persists : ∀ m ≥ cut, RequestRecorded (r.state m) req)
        (answered : ∀ m ≥ cut, DurableReply (r.state m) req ≠ none) :
        ∃ k ≥ n, (∃ reply, (project r input).senderReceipt k req = some reply ∧
          DurableReply (r.state k) req = some reply) ∨ ReplyDischarged r n k req := by
      obtain ⟨k, later, reply, got, correct⟩ :=
        untilReceipt r boot fair.2.2.1 input.limits configured req nonWork n cut after noPrior persists answered
      exact ⟨k, later, .inl ⟨reply, got, correct⟩⟩
    cases req with
    | work id =>
      rcases trigger with (tag | ⟨got, same, lose⟩) | (tag | ⟨got, same, silence⟩)
      · exact (senderActionNotWork ((r.senderMoveAt n _).mp tag).2.2 id rfl).elim
      · cases same
        obtain ⟨k, later, reply, got, correct⟩ :=
          observedWorkEventuallyReceived r input boot causal fair n id (.inl lose) recorded
        exact ⟨k, later, .inl ⟨reply, got, correct⟩⟩
      · exact (senderActionNotWork ((r.senderMoveAt n _).mp tag).2.2 id rfl).elim
      · cases same
        obtain ⟨k, later, reply, got, correct⟩ :=
          observedWorkEventuallyReceived r input boot causal fair n id (.inr silence) recorded
        exact ⟨k, later, .inl ⟨reply, got, correct⟩⟩
    | grant id =>
      change (fleet (r.state n)).grants id ≠ none at recorded
      cases saved : (fleet (r.state n)).grants id with
      | none => exact (recorded saved).elim
      | some res =>
        cases route : res.route with
        | alreadyWorking => exact ⟨n, Nat.le_refl _, .inr ⟨res, saved, .inl route⟩⟩
        | needsGrant =>
          obtain ⟨cut, later, answered⟩ :=
            grantEventuallyAnswered r input boot causal fair configured n id res saved route
          apply receiveLater cut later (by intro _ h; cases h) ?_ answered
          intro m after
          have known := (R9.canonicalRequestsPersist r n).1 id res saved m (by omega)
          change (fleet (r.state m)).grants id ≠ none
          rw [known]; intro impossible; cases impossible
    | terminal id =>
      change (fleet (r.state n)).finalRequests id ≠ none at recorded
      cases saved : (fleet (r.state n)).finalRequests id with
      | none => exact (recorded saved).elim
      | some req =>
        obtain ⟨cut, later, answered⟩ := terminalEventuallyAnswered r input boot causal fair n id req saved
        apply receiveLater cut later (by intro _ h; cases h) ?_ answered
        intro m after
        have known := R9.terminalRequestPersists r n id req saved m (by omega)
        change (fleet (r.state m)).finalRequests id ≠ none
        rw [known]; intro impossible; cases impossible
    | parent key =>
      obtain ⟨cut, later, answered⟩ := parentEventuallyAnswered r input boot causal fair n key recorded
      exact receiveLater cut later (by intro _ h; cases h)
        (fun m after => parentRecordedPersists r n m (by omega) key recorded) answered

/-- Instantiate the certificate on the fair alternating-recovery tape, which
has real admission grant traffic and an attached replay cursor. -/
theorem allReplyTransportWitness :
    ∃ (r : Runner Original) (input : InputTrace),
      Boots r ∧ CausalInputs r input ∧ Temporal r ∧ AllReplyTransport r (project r input) := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let r := (R9A.alternatingPrefix merge).join (R9A.alternatingSettledTail merge) rfl rfl rfl
  have boot : Boots r := by
    refine ⟨⟨1, 1, 1, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
    · intro _ tracked
      exact (Option.some.inj tracked).symm
    · intro _ impossible
      cases impossible
  have causal := R9A.alternatingCausalInputs merge
  have fair : Temporal r := R9A.alternatingTemporal merge
  exact ⟨r, _, boot, causal, fair, certifiedAllReplyTransport r _ boot causal fair⟩

#print axioms certifiedAllReplyTransport
#print axioms allReplyTransportWitness

end Engine.V7.Contracts.Proofs.R12a2.ReplyTransport
