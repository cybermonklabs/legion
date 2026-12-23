import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def outgoing (s : TimedFleet.State) (id : SessionId) (ticket : StartClock) : TimedFleet.State :=
  let w := s.fleet.engine.world
  { s with
    fleet := { s.fleet with engine := { s.fleet.engine with world := { w with daemon := {
      w.daemon with runtimeOutbox := put w.daemon.runtimeOutbox id (some ticket.key) } } } }
    sent := put s.sent id (some ()) }

/-- The send body can apply the exact pending ticket without accepting a
runtime receipt or writing a different attempt's outbox. -/
private theorem coreSend (s : TimedFleet.State) (id : SessionId) (ticket : StartClock)
    (pending : s.pending id ticket) (openRelease : s.fleet.startsOpen)
    (current : s.current ticket.key) : TimedFleet.Step s .daemon (.send id) (outgoing s id ticket) := by
  obtain ⟨row, found, exactKey, _⟩ := current
  exact .send _ _ _ _ pending (.engine _ _ _ _ (.engine _ _ _ _
    (.sendStart _ _ ⟨ticket.key, ticket.role, .pending⟩ row pending.2.2 rfl found exactKey) rfl)
    trivial openRelease)

private theorem sendCapture (s : RuleRunner.State) (id : SessionId) (ticket : StartClock) (row : Issue)
    (found : (world s).dispatch.issues ticket.key.issue = some row)
    (pending : s.fleet.pending id ticket) (stepless : row.stepless = true)
    (intent : OpaqueModeDrain.Effect) (identity : NativeDrain.address intent = (.start, id))
    (stored : (s.native.drain.rows ticket.key.issue).effects (.start, id) = some intent)
    (active : (s.native.drain.ledger s.fleet ticket.key.issue).activeAt row intent)
    (noReceipt : (s.native.drain.rows ticket.key.issue).receipts (.start, id) = none)
    (noDisposition : (s.native.drain.rows ticket.key.issue).dispositions (.start, id) = none)
    (executionFresh : (s.native.drain.rows ticket.key.issue).effects (.executionGrant, id) = none) :
    s.native.drain.permitsFleet s.fleet (.send id) (outgoing s.fleet id ticket) .original := by
  let before := s.fleet
  let after := outgoing before id ticket
  let w := NativeDrain.world before
  have readAttempt : w.daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩ := pending.2.2
  have markSent : after.sent id = some () := by simp [after, outgoing, put]
  have exactOutbox : (NativeDrain.world after).daemon.runtimeOutbox id = some ticket.key := by
    simp [after, outgoing, NativeDrain.world, put]
  refine ⟨fun i x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, other⟩ effect queued
    cases kind <;> try cases queued
    by_cases thisId : other = id
    · subst other
      change (if id = id then
        match w.daemon.attempts id, (s.native.drain.rows i).effects (.start, id) with
        | some a, some old =>
          if a.key.issue = i ∧ after.sent id = some () then some { old with kind := .executionGrant } else none
        | _, _ => none
        else none) = some effect at queued
      simp only [readAttempt, ite_true] at queued
      cases source : (s.native.drain.rows i).effects (.start, id) with
      | none => rw [source] at queued; contradiction
      | some old =>
        rw [source] at queued
        by_cases thisIssue : ticket.key.issue = i
        · subst i
          simp [markSent] at queued
          have same : intent = old := Option.some.inj (stored.symm.trans source)
          subst old
          subst effect
          refine ⟨?_, executionFresh, row, found, active⟩
          have idEq : intent.id = id := congrArg Prod.snd identity
          simp [NativeDrain.address, idEq]
        · simp [thisIssue] at queued
    · simp [NativeDrain.captureQueue, thisId] at queued
  · rintro i ⟨kind, other⟩ took
    cases kind <;> try cases took
    change (decide (id = other ∧ after.sent other = some ()) &&
      (w.daemon.attempts other).any (fun a =>
        decide (a.key.issue = i ∧ (NativeDrain.world after).daemon.runtimeOutbox other = some a.key))) = true at took
    have sameId : id = other := (of_decide_eq_true (Bool.and_eq_true_iff.mp took).1).1
    subst other
    rw [readAttempt] at took
    have issue : ticket.key.issue = i := by
      simpa [markSent, exactOutbox] using took
    subst i
    refine ⟨?_, ?_⟩
    · intro actual present
      have same : intent = actual := Option.some.inj (stored.symm.trans present)
      subst actual
      exact ⟨row, found, Or.inl active, noReceipt, noDisposition, stepless⟩
    · intro absent
      cases absent.symm.trans stored

/-- A current ticket with its exact still-unconsumed stamp can send
at a quiet joint opportunity. No assumed start or send appears in these
guards, and they apply identically to plain and reconnect-tracked routes. -/
theorem pendingTicketCanSend (s : RuleRunner.State) (id : SessionId) (ticket : StartClock)
    (pending : PendingStart s id ticket) (openRelease : s.fleet.fleet.startsOpen)
    (current : s.fleet.current ticket.key) (quiet : s.native.pendingInput = none)
    (keeps : s.keepsMode s.fleet) (noOlder : Original.permitsEpoch s.fleet ticket.key)
    (online : ∀ cursor, s.gap = some cursor → cursor.connected = true ∧
      (cursor.withFleet s.fleet).beforeNewAct ticket.key)
    (stamp : ∃ row, (world s).dispatch.issues ticket.key.issue = some row ∧ row.stepless = true ∧
      let intent : OpaqueModeDrain.Effect := ⟨id, .start, .a2, row.modeEpoch⟩
      (s.native.drain.rows ticket.key.issue).effects (.start, id) = some intent ∧
      (s.native.drain.ledger s.fleet ticket.key.issue).activeAt row intent ∧
      (s.native.drain.rows ticket.key.issue).receipts (.start, id) = none ∧
      (s.native.drain.rows ticket.key.issue).dispositions (.start, id) = none ∧
      (s.native.drain.rows ticket.key.issue).effects (.executionGrant, id) = none) :
    ∃ label next, timedEvent label = some (.send id) ∧ RuleRunner.Step Original s .daemon label next ∧
      RuleRunner.NativeUrgency.permits Original s label ∧
      next.fleet.sent id = some () ∧ (world next).daemon.runtimeOutbox id = some ticket.key := by
  obtain ⟨row, found, stepless, actual, active, noReceipt, noDisposition, fresh⟩ := stamp
  let t := outgoing s.fleet id ticket
  have armed : s.fleet.pending id ticket := ⟨pending.1, pending.2.2.1, pending.2.2.2⟩
  have edge := coreSend s.fleet id ticket armed openRelease current
  have sameMode : s.keepsMode t := keeps
  have admits : Original.permitsNativeFleet s (.send id) t := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · refine ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], trivial, ?_⟩
      intro a recorded
      have same : (⟨ticket.key, ticket.role, .pending⟩ : Attempt) = a := Option.some.inj (armed.2.2.symm.trans recorded)
      subst a
      exact ⟨Or.inl current, noOlder⟩
  have capture : Original.permitsDrainFleet s (.send id) t := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · exact sendCapture s id ticket row found armed stepless _ rfl actual active noReceipt noDisposition fresh
  have ordinary (e : RuleRunner.Event) : RuleRunner.NativeUrgency.permits Original s e :=
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))
  have sent : t.sent id = some () := by simp [t, outgoing, put]
  have outbox : (NativeDrain.world t).daemon.runtimeOutbox id = some ticket.key := by
    simp [t, outgoing, NativeDrain.world, put]
  cases attached : s.gap with
  | none => exact ⟨.fleet _, _, rfl, .fleet s (.native edge) (RuleRunner.State.keepsModeAtOfKeepsMode sameMode)
      attached (Or.inl rfl) (Or.inl rfl) admits capture, ordinary _, sent, outbox⟩
  | some cursor =>
    let g := cursor.withFleet s.fleet
    have read := online cursor attached
    have guard : g.actGuard (.send id) := by
      intro a recorded
      have same : (⟨ticket.key, ticket.role, .pending⟩ : Attempt) = a := Option.some.inj (armed.2.2.symm.trans recorded)
      subst a
      exact read.2
    have move : GapControls.Step .original g .daemon (.fleet (.send id)) (g.afterFleet .daemon t) :=
      .native g edge (Or.inr read.1) (Or.inl guard)
    have native : Original.permitsNativeGap s (.fleet (.send id)) t := by
      cases configured : s.native.limits <;> simp [RuleRunner.Rules.permitsNativeGap, configured, admits]
    have drain : Original.permitsDrainGap s (.fleet (.send id)) t := by
      cases configured : s.native.limits <;> simp [RuleRunner.Rules.permitsDrainGap, configured, capture]
    exact ⟨.gap (.fleet _), _, rfl,
      .gap s attached move (RuleRunner.State.keepsModeAtOfKeepsMode sameMode) (Or.inl rfl) native drain,
      ordinary _, sent, outbox⟩

#print axioms pendingTicketCanSend

end Engine.V7.Contracts.Proofs.R9A
