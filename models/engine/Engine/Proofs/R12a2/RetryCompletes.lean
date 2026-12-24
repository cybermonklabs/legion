import Engine.Proofs.Outbox.WorkProgress

namespace Engine.V7.Contracts.Proofs.R12a2.RetryCompletes
open Engine.V6 TimedFleet RuleRunner

private abbrev Cursor := RequestTransport.Cursor
private abbrev Move := RequestTransport.Step .original
private abbrev NativeEvent := RuleRunner.Event

private theorem policy (r : Runner Original) (n : Nat) : r.policy n = Original := by simp [Runner.policy]

private theorem nativeCursorEdge {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p e t) : t.request = s.request ∨
      ∃ before after label, s.request = some before ∧ t.request = some after ∧
        e = .request label ∧ RequestTransport.Step .original s.fleet before p label after := by
  cases move <;> try exact .inl rfl
  case request => exact .inr ⟨_, _, _, by assumption, rfl, rfl, by assumption⟩

theorem cursorEdge (r : Runner Original) (n : Nat) :
    (r.state (n + 1)).request = (r.state n).request ∨
      ∃ before after e, (r.state n).request = some before ∧ (r.state (n + 1)).request = some after ∧
        r.event n = .request e ∧ Move (r.state n).fleet before (r.owner n) e after := by
  have valid := r.valid n
  cases tag : r.senderEvent n with
  | some action =>
    exact .inl (congrArg RuleRunner.State.request ((r.senderMoveAt n action).mp tag).2.1)
  | none =>
    rw [tag] at valid
    have move := valid.1
    change RuleRunner.Step (r.policy n) _ _ _ _ at move
    rw [policy] at move
    exact nativeCursorEdge move

private def ReplyFrame (s t : Fleet.State) : Prop :=
  ∀ id reply, s.workReplies id = some reply → t.workReplies id = some reply

private theorem sameReplies {s t : Fleet.State} (same : t.workReplies = s.workReplies) : ReplyFrame s t :=
  fun id _ found => (congrFun same id).trans found

private theorem writesFresh {table : Table Nat WorkReply} {id : Nat} {reply : WorkReply}
    (fresh : table id = none) : ∀ i v, table i = some v → put table id (some reply) i = some v := by
  intro i value found
  by_cases same : i = id
  · subst i; rw [fresh] at found; cases found
  · simpa [put, same] using found

private theorem workKeepsReply {s : Fleet.State} {p e t} (step : WorkStep s.work p e t) :
    ReplyFrame s (s.applyWork t) := by
  cases step <;> try exact sameReplies rfl
  all_goals exact writesFresh (by assumption)

private theorem fleetKeepsReply {s t : Fleet.State} {p a} (edge : Fleet.Step s p a t) : ReplyFrame s t := by
  cases edge <;> try exact sameReplies rfl
  case work => exact workKeepsReply (by assumption)

private theorem timedKeepsReply {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    ReplyFrame s.fleet t.fleet :=
  fleetKeepsReply (TimedFleet.projectsFleet step)

private theorem observedKeepsReply {s t : TimedFleet.State} {e} (step : AdmissionControls.DispatchObservation s e t) :
    ReplyFrame s.fleet t.fleet := by cases step <;> exact sameReplies rfl

private theorem finalizedKeepsReply {allow} {s next : NativeFinalization.State} {f t p e}
    (move : NativeFinalization.StepWith allow s f p e next t) : ReplyFrame f.fleet t.fleet := by
  cases move <;> try exact sameReplies rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact sameReplies rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact sameReplies rfl

private theorem dutyKeepsReply {s next : NativeDuties.State} {z z' : NativeFinalization.State} {f t p e}
    (move : NativeDuties.Step s f z p e next t z') : ReplyFrame f.fleet t.fleet := by
  cases move <;> try exact sameReplies rfl
  case delivery => cases ‹NativeDuties.Duty› <;> exact sameReplies rfl
  case finalized =>
    expose_names
    have replies := finalizedKeepsReply recorded
    exact replies

private theorem nativeKeepsReply {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) : ReplyFrame (fleet s) (fleet t) := by
  cases step <;> try exact sameReplies rfl
  case fleet => exact timedKeepsReply (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith .original _ _ _ _› <;> first
    | exact timedKeepsReply (by assumption)
    | exact observedKeepsReply (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with raw | ⟨_, raw⟩
    · exact timedKeepsReply raw
    · exact observedKeepsReply raw
  case gap =>
    cases ‹GapControls.Step .original _ _ _ _› <;> first
      | exact sameReplies rfl | exact timedKeepsReply (by assumption) | contradiction
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedKeepsReply (Audit.originalStep publish)
    · exact sameReplies rfl
  case workerClock => expose_names; cases move <;> exact sameReplies rfl
  case workerDueSource => expose_names; cases move <;> exact sameReplies rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
      | exact sameReplies rfl | exact timedKeepsReply (by assumption) | contradiction | skip
    case cancelWorkerReservation => unfold NativeDrain.writeWorkerRedecision; split <;> exact sameReplies rfl
  case dutyInput =>
    expose_names
    cases move <;> first
      | exact sameReplies rfl | exact dutyKeepsReply (by assumption)
  case trainInput =>
    cases ‹NativeFinalization.Intake _ _ _ _ _ _› <;> first
      | exact sameReplies rfl | exact finalizedKeepsReply (by assumption)
  case duties => exact dutyKeepsReply (by assumption)
  case finalization => exact finalizedKeepsReply (by assumption)
  case creditWrongDelivery =>
    expose_names
    simp [RuleRunner.Rules.creditsWrongDelivery] at fault

private theorem sameReplyAt (r : Runner Original) (n : Nat) : ReplyFrame (fleet (r.state n)) (fleet (r.state (n + 1))) := by
  have valid := r.valid n
  cases tag : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp tag).2.1]; exact sameReplies rfl
  | none =>
    rw [tag] at valid
    have move := valid.1
    change RuleRunner.Step (r.policy n) _ _ _ _ at move
    rw [policy] at move
    exact nativeKeepsReply move

private theorem replyPersists (r : Runner Original) (n id : Nat) (reply : WorkReply)
    (found : (fleet (r.state n)).workReplies id = some reply) (m : Nat) (later : n ≤ m) :
    (fleet (r.state m)).workReplies id = some reply := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  induction k with
  | zero => exact found
  | succ k ih => exact sameReplyAt r (n + k) id reply (ih (Nat.le_add_right ..))

private theorem wireAfterMove {f before after p e} (move : Move f before p e after) (reply : WorkReply)
    (wire : after.wire = some reply)
    (old : before.wire = some reply → f.fleet.workReplies before.id = some reply) :
    f.fleet.workReplies after.id = some reply := by
  cases move <;> first
  | exact old wire
  | cases wire; assumption
  | cases wire

private theorem wireAuthentic (r : Runner Original) (boot : Boots r) (n : Nat) :
    ∀ c reply, (r.state n).request = some c → c.wire = some reply →
      (fleet (r.state n)).workReplies c.id = some reply := by
  induction n with
  | zero =>
    intro c reply seen wire
    have init := boot.2.2.2.1 c seen
    rw [init] at wire
    cases wire
  | succ n prior =>
    intro c reply seen wire
    rcases cursorEdge r n with held | ⟨old, after, e, oldSeen, afterSeen, _, move⟩
    · rw [held] at seen
      exact sameReplyAt r n c.id reply (prior c reply seen wire)
    · have same := Option.some.inj (afterSeen.symm.trans seen)
      subst c
      apply sameReplyAt r n
      exact wireAfterMove move reply wire (prior _ _ oldSeen)

private theorem urgentFields {rules : Rules} {s t : RuleRunner.State} {p e item}
    (edge : RuleRunner.Step rules s p e t) (urgent : NativeUrgency.handles item e) :
    t.native.pendingInput = none ∧ t.request = s.request := by
  cases item with
  | ready id =>
    rcases urgent with rfl | rfl | rfl <;> cases edge <;> exact ⟨rfl, rfl⟩
  | stopFeed receipt =>
    change e = .applyStop receipt at urgent
    subst e
    cases edge
    exact ⟨rfl, rfl⟩

private theorem quietCursor (r : Runner Original) (limits : Limits) (n : Nat)
    (configured : (r.state n).native.limits = some limits) (c : Cursor) (seen : (r.state n).request = some c) :
    ∃ m ≥ n, (r.state m).native.pendingInput = none ∧ (r.state m).request = some c := by
  cases waiting : (r.state n).native.pendingInput with
  | none => exact ⟨n, Nat.le_refl _, waiting, seen⟩
  | some buffer =>
    have handles := r.originalHandlesBuffered n configured waiting
    have edge := r.nativeStepAt n _ rfl (by
      intro a impossible
      rw [impossible] at handles
      cases buffer <;> simp [NativeUrgency.handles] at handles)
    refine ⟨n + 1, Nat.le_succ _, ?_⟩
    obtain ⟨quiet, frame⟩ := urgentFields edge handles
    exact ⟨quiet, frame.trans seen⟩

private theorem quietPermits (s : RuleRunner.State) (quiet : s.native.pendingInput = none) (e : NativeEvent) :
    NativeUrgency.permits Original s e := .inr (.inl (by simp [Rules.allowsNormal, quiet]))

private theorem cursorStillOpen {f before after p e} (step : Move f before p e after)
    (blank : before.receipt = none) (notReceive : e ≠ .receive before.id) :
    after.id = before.id ∧ after.receipt = none := by
  cases step <;> first | exact ⟨rfl, blank⟩ | exact (notReceive rfl).elim

private theorem sameOpenCursor (r : Runner Original) (n id : Nat) (c : Cursor)
    (seen : (r.state n).request = some c) (number : c.id = id) (fresh : c.receipt = none)
    (noReceive : ∀ k ≥ n, r.event k ≠ .request (.receive id)) (m : Nat) (later : n ≤ m) :
    ∃ d, (r.state m).request = some d ∧ d.id = id ∧ d.receipt = none := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  induction k with
  | zero => exact ⟨c, seen, number, fresh⟩
  | succ k prior =>
    obtain ⟨d, atD, same, blank⟩ := prior (Nat.le_add_right ..)
    rcases cursorEdge r (n + k) with held | ⟨before, after, e, atBefore, atAfter, label, step⟩
    · exact ⟨d, held.trans atD, same, blank⟩
    · have equal := Option.some.inj (atBefore.symm.trans atD)
      subst d
      obtain ⟨identity, stillOpen⟩ := cursorStillOpen step blank (by
        intro got
        exact noReceive (n + k) (Nat.le_add_right ..) (label.trans (congrArg RuleRunner.Event.request (got.trans (congrArg RequestTransport.Event.receive same)))))
      exact ⟨after, atAfter, identity.trans same, stillOpen⟩

private theorem receiveResult {v f c d p id} (step : RequestTransport.Step v f c p (.receive id) d) :
    c.id = id ∧ d.id = id ∧ ∃ reply, c.wire = some reply ∧ d.receipt = some reply := by
  cases step
  exact ⟨rfl, rfl, _, by assumption, rfl⟩

theorem firedReceive (r : Runner Original) (boot : Boots r) (k id : Nat)
    (selected : r.event k = .request (.receive id)) :
    ∃ reply next, (r.state (k + 1)).request = some next ∧ next.id = id ∧ next.receipt = some reply ∧
      (fleet (r.state k)).workReplies id = some reply := by
  obtain ⟨c, next, current, later, step⟩ := r.requestMoveAt k selected
  obtain ⟨identity, nextId, reply, wire, accepted⟩ := receiveResult step
  exact ⟨reply, next, later, nextId, accepted, identity ▸ wireAuthentic r boot k c reply current wire⟩

private theorem nativeRetryClears {rules : Rules} {s t : RuleRunner.State} {p id}
    (step : RuleRunner.Step rules s p (.request (.retry id)) t) :
    ∃ d, t.request = some d ∧ d.timedOut = false ∧ t.native.pendingInput = s.native.pendingInput := by
  cases step
  cases ‹RequestTransport.Step _ _ _ _ _ _›
  exact ⟨_, rfl, rfl, rfl⟩

private theorem retryClears (r : Runner Original) (k id : Nat) (selected : r.event k = .request (.retry id)) :
    ∃ d, (r.state (k + 1)).request = some d ∧ d.timedOut = false ∧
      (r.state (k + 1)).native.pendingInput = (r.state k).native.pendingInput :=
  nativeRetryClears (r.nativeStepAt k _ selected (by intro a nope; cases nope))

private theorem publishResult {v f c d p id} (step : RequestTransport.Step v f c p (.publish id) d) :
    ∃ reply, d.wire = some reply := by
  cases step
  exact ⟨_, rfl⟩

private theorem publishWritesWire (r : Runner Original) (k id : Nat) (selected : r.event k = .request (.publish id)) :
    ∃ d reply, (r.state (k + 1)).request = some d ∧ d.wire = some reply := by
  obtain ⟨c, d, _, later, step⟩ := r.requestMoveAt k selected
  obtain ⟨reply, wire⟩ := publishResult step
  exact ⟨d, reply, later, wire⟩

private theorem requestQuiet (r : Runner Original) (limits : Limits) (k : Nat) (e : RequestTransport.Event)
    (configured : (r.state k).native.limits = some limits) (selected : r.event k = .request e) :
    (r.state k).native.pendingInput = none := by
  cases waiting : (r.state k).native.pendingInput with
  | none => rfl
  | some buffer =>
    have urgent := r.originalHandlesBuffered k configured waiting
    rw [selected] at urgent
    cases buffer <;> simp [NativeUrgency.handles] at urgent

theorem certifiedRetryCompletes : CertifiedOriginal Temporal (fun r _ => Contracts.RetryCompletes r) := by
  intro r input boot causal fair n id c duty seen number recorded _ fresh
  have stored := (R9.canonicalRequestsPersist r n).2 id duty recorded
  have initial : (r.state 0).native.limits = some input.limits := by
    have fits := causal.1
    unfold FitsInputs at fits
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, h⟩ := fits
    exact h
  have config (m : Nat) := (r.configurationIsImmutable m).trans initial
  by_cases fired : ∃ k ≥ n, r.event k = .request (.receive id)
  · obtain ⟨k, later, selected⟩ := fired
    obtain ⟨reply, d, wrote, same, got, durable⟩ := firedReceive r boot k id selected
    exact ⟨k, later, selected, reply, d, wrote, same, got, durable, stored k later⟩
  · have noReceive (k : Nat) (later : n ≤ k) : r.event k ≠ .request (.receive id) :=
      fun h => fired ⟨k, later, h⟩
    have cursors := sameOpenCursor r n id c seen number fresh noReceive
    have existsReply : ∃ m ≥ n, ∃ reply, (fleet (r.state m)).workReplies id = some reply := by
      cases present : (fleet (r.state n)).workReplies id with
      | some reply => exact ⟨n, Nat.le_refl _, reply, present⟩
      | none =>
        obtain ⟨m, after, reply, _, _, wrote, _⟩ :=
          Outbox.workRepliesProgress r boot fair.2.1 input.limits config n id duty recorded present
        exact ⟨m + 1, by omega, reply, wrote⟩
    obtain ⟨answered, after, reply, wrote⟩ := existsReply
    have durable := replyPersists r answered id reply wrote
    have receives : Services r .daemon (· = .request (.receive id)) := fair.2.2.1.1 id
    have quietWire (j : Nat) (lower : n ≤ j) (d : Cursor) (found : (r.state j).request = some d)
        (wire : d.wire ≠ none) :
        ∃ m ≥ j, ∃ t, RuleRunner.Step (r.policy m) (r.state m) .daemon (.request (.receive id)) t ∧
          NativeUrgency.permits (r.policy m) (r.state m) (.request (.receive id)) := by
      obtain ⟨m, later, quiet, atD⟩ := quietCursor r input.limits j (config j) d found
      obtain ⟨now, atNow, key, openAt⟩ := cursors m (Nat.le_trans lower later)
      have equal := Option.some.inj (atNow.symm.trans atD)
      subst now
      cases wireAt : d.wire with
      | none => exact (wire wireAt).elim
      | some response =>
        simp only [policy]
        exact ⟨m, later, _, key ▸ RuleRunner.Step.request _ atD (.receive d response wireAt openAt),
          quietPermits _ quiet _⟩
    have emptyTail : ∃ lower ≥ answered, ∀ m ≥ lower, ∀ d, (r.state m).request = some d → d.wire = none := by
      apply Classical.byContradiction
      intro noTail
      have recur (k : Nat) (later : answered ≤ k) :
          ∃ m ≥ k, ∃ d, (r.state m).request = some d ∧ d.wire ≠ none := by
        apply Classical.byContradiction
        intro absent
        exact noTail ⟨k, later, fun m bound d found => Classical.byContradiction
          (fun notEmpty => absent ⟨m, bound, d, found, notEmpty⟩)⟩
      obtain ⟨m, later, _, selected⟩ := receives answered (by
        intro k lower
        obtain ⟨j, farther, d, found, wire⟩ := recur k lower
        obtain ⟨m, last, t, move, allowed⟩ := quietWire j (by omega) d found wire
        exact ⟨m, Nat.le_trans farther last, _, t, rfl, move, allowed⟩)
      exact noReceive m (by omega) selected
    obtain ⟨cut, cutAfter, empty⟩ := emptyTail
    have noPublish (k : Nat) (lower : cut ≤ k) : r.event k ≠ .request (.publish id) := by
      intro selected
      obtain ⟨d, payload, saved, wire⟩ := publishWritesWire r k id selected
      rw [empty (k + 1) (by omega) d saved] at wire
      cases wire
    have publishes : Services r .dispatch (· = .request (.publish id)) := fair.2.2.1.2.1 id
    have timedOutTail : ∃ lower ≥ cut, ∀ m ≥ lower, (r.state m).native.pendingInput = none →
        ∀ d, (r.state m).request = some d → d.timedOut = true := by
      apply Classical.byContradiction
      intro noTimedOutTail
      have recur (k : Nat) (later : cut ≤ k) :
          ∃ m ≥ k, ∃ d, (r.state m).native.pendingInput = none ∧ (r.state m).request = some d ∧ d.timedOut = false := by
        apply Classical.byContradiction
        intro absent
        exact noTimedOutTail ⟨k, later, fun m bound quiet d found => by
          cases value : d.timedOut
          · exact (absent ⟨m, bound, d, quiet, found, value⟩).elim
          · rfl⟩
      obtain ⟨m, later, _, selected⟩ := publishes cut (by
        intro k lower
        obtain ⟨m, later, d, quiet, found, untimed⟩ := recur k lower
        obtain ⟨now, atNow, key, openAt⟩ := cursors m (by omega)
        have equal := Option.some.inj (atNow.symm.trans found)
        subst now
        have write := RuleRunner.Step.request (rules := Original) _ found
          (.publish d duty reply (key.symm ▸ stored m (by omega)) (key.symm ▸ durable m (by omega))
            (empty m (by omega) d found) openAt untimed)
        simp only [policy]
        exact ⟨m, later, _, _, rfl, key ▸ write, quietPermits _ quiet _⟩)
      exact noPublish m later selected
    obtain ⟨last, lastAfter, expired⟩ := timedOutTail
    have retries : Services r .daemon (· = .request (.retry id)) := fair.1.2.2.2.1 id
    obtain ⟨m, later, _, selected⟩ := retries last (by
      intro k enough
      obtain ⟨m, after, quiet⟩ := R9.nextQuietSample r input.limits k config
      obtain ⟨d, found, key, openAt⟩ := cursors m (by omega)
      have lawful : d.retryValid id := ⟨openAt, expired m (by omega) quiet d found, key.symm⟩
      simp only [policy]
      exact ⟨m, after, _, _, rfl,
        .request _ found (.retry d id duty (key.symm ▸ stored m (by omega))
          (.inl ⟨lawful, by decide⟩)), quietPermits _ quiet _⟩)
    obtain ⟨d, found, untimed, quiet⟩ := retryClears r m id selected
    have expiredAgain := expired (m + 1) (by omega) (quiet.trans (requestQuiet r _ m _ (config m) selected)) d found
    rw [untimed] at expiredAgain
    cases expiredAgain

#print axioms certifiedRetryCompletes
#print axioms cursorEdge
#print axioms firedReceive

#print axioms ReplyFrame

end Engine.V7.Contracts.Proofs.R12a2.RetryCompletes
