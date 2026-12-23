import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a.StopContinuation

open Engine.V6 TimedFleet

private def answer (s : RuleRunner.State) (action : TerminalAction) (next : TerminalState) : RuleRunner.State :=
  let f := s.fleet.afterBase (.terminal action) ((fleet s).applyTerminal next)
  { s with fleet := f, native := s.native.captureFleet s.fleet (.base (.terminal action)) f }

def submit (s : RuleRunner.State) (id : Nat) (request : TerminalRequest) : RuleRunner.State :=
  let term := (fleet s).terminal
  answer s (.submit id) { term with outbox := put term.outbox id (some request) }

noncomputable def commit (s : RuleRunner.State) (id : Nat) (key : EscalationKey) (row : Issue)
    (actor : StopActor) : RuleRunner.State :=
  let term := (fleet s).terminal
  let next := (fleet s).applyTerminal { term with
    engine := { term.engine with world := term.engine.world.stopFamily key row actor }
    replies := put term.replies id (some .committed) }
  let f := { s.fleet with fleet := next }
  { s with fleet := f, native := s.native.captureFleet s.fleet (.base (.terminal (.answer id))) f }

theorem stopFramesModes (w : World) (key : EscalationKey) (row : Issue) (actor : StopActor)
    (current : w.dispatch.issues key.issue = some row) :
    ∀ i x, w.dispatch.issues i = some x → ∃ y, (w.stopFamily key row actor).dispatch.issues i = some y ∧
      y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless := by
  intro i x found
  by_cases root : i = key.issue
  · subst i
    cases Option.some.inj (current.symm.trans found)
    exact ⟨row.withStop key actor, by simp [World.stopFamily, put], rfl, rfl⟩
  · by_cases descendant : w.stopDescendant key.issue i = true
    · by_cases done : x.row.status = .done
      · exact ⟨x, by simp [World.stopFamily, put, root, descendant, found, done], rfl, rfl⟩
      · exact ⟨x.withStop (x.key i) actor, by simp [World.stopFamily, put, root, descendant, found, done], rfl, rfl⟩
    · exact ⟨x, by simp [World.stopFamily, put, root, descendant, found], rfl, rfl⟩

def phaseRow (s : RuleRunner.State) (id : Nat) (key : EscalationKey) (mode : Nat) : Prop :=
  (s.native.drain.rows key.issue).effects (.terminalRequest, id) = none ∧
  (s.native.drain.rows key.issue).receipts (.terminalRequest, id) = none ∧
  (s.native.drain.rows key.issue).dispositions (.terminalRequest, id) = none ∧
  s.native.drain.control key.issue = none ∧
  ∃ row, (world s).dispatch.issues key.issue = some row ∧ row.stepless = true ∧ row.modeEpoch = mode

/-- Author a real terminal envelope and let Dispatch commit it before the stop
feed arrives. The stamp comes from that exact authoring edge. -/
theorem terminalStopEdges (rules : Rules) (s : RuleRunner.State) (id : Nat) (key : EscalationKey)
    (row : Issue) (actor : StopActor) (attempt : SessionId) (limits : NativeTiming.Limits)
    (found : (world s).dispatch.issues key.issue = some row) (sameKey : key = row.key key.issue)
    (active : row.active) (authorized : row.custody.authorizesStop actor)
    (authority : ∀ a, actor = .architect a → (world s).currentArchitect key attempt)
    (fresh : (fleet s).finalRequests id = none) (pending : (fleet s).finalReplies id = none)
    (frame : phaseRow s id key row.modeEpoch)
    (mode : rules.mode = .original) (parent : rules.parent = .original)
    (unconfiguredMode : s.modeIssue = none) (untracked : s.gap = none)
    (configured : s.native.limits = some limits) (normal : rules.allowsNormal s.native) :
    let req : TerminalRequest := .stop key actor row.modeEpoch attempt
    let q := submit s id req
    let t := commit q id key row actor
    RuleRunner.Step rules s .agent (.fleet (.base (.terminal (.submit id)))) q ∧
    RuleRunner.Step rules q .dispatch (.fleet (.base (.terminal (.answer id)))) t ∧
    (fleet t).finalReplies id = some .committed := by
  let req : TerminalRequest := .stop key actor row.modeEpoch attempt
  let q := submit s id req
  let t := commit q id key row actor
  let stamp : OpaqueModeDrain.Effect := ⟨id, .terminalRequest, .a2, row.modeEpoch⟩
  obtain ⟨noStamp, noReceipt, noDisposition, control, x, known, stepless, epoch⟩ := frame
  have eq : row = x := Option.some.inj (found.symm.trans known)
  subst x
  have nativeFound : (NativeDrain.world s.fleet).dispatch.issues key.issue = some row := found
  have atQ : (NativeDrain.world q.fleet).dispatch.issues key.issue = some row := found
  have pendingQ : q.fleet.fleet.finalReplies id = none := pending
  have qConfigured : q.native.limits = some limits := configured
  have qNormal : rules.allowsNormal q.native := normal
  have nextRequest : (fleet q).finalRequests id = some req := by
    change put (fleet s).finalRequests id (some req) id = some req
    simp [put]
  have reply : (fleet t).finalReplies id = some .committed := by
    change put (fleet s).finalReplies id (some TerminalReply.committed) id = some TerminalReply.committed
    simp [put]
  have sub : Fleet.Step (fleet s) .agent (.terminal (.submit id)) (fleet q) :=
    .terminal _ _ _ _ (.submit _ id req fresh ⟨row, found, sameKey, authorized, rfl, authority⟩) trivial
  have actual : TerminalCommit req (world q) (world t) :=
    .stop _ key actor row.modeEpoch attempt row found sameKey active authorized rfl authority
  have ack : Fleet.Step (fleet q) .dispatch (.terminal (.answer id)) (fleet t) :=
    .terminal (fleet q) _ _ _ (.accept (fleet q).terminal id req (world t) nextRequest pendingQ actual) trivial
  have activeStamp : (s.native.drain.ledger s.fleet key.issue).activeAt row stamp := by
    simp [NativeDrain.Ledger.activeAt, NativeDrain.State.ledger, control, nativeFound, NativeDrain.issueMode,
      stepless, stamp]
  have queuedStamp : NativeDrain.captureQueue s.native.drain s.fleet q.fleet
      (.base (.terminal (.submit id))) key.issue (.terminalRequest, id) = some stamp := by
    change (if decide (id = id ∧ (fleet s).finalRequests id = none) &&
        ((fleet q).finalRequests id).any (fun q => decide (q.key.issue = key.issue)) then
      ((world s).dispatch.issues key.issue).map (fun x =>
        (⟨id, .terminalRequest, NativeDrain.issueMode x,
          ((fleet q).finalRequests id).map (fun
            | .close _ _ epoch _ | .stop _ _ epoch _ => epoch) |>.getD x.modeEpoch⟩ : OpaqueModeDrain.Effect))
      else none) = some stamp
    simp [fresh, nextRequest, found, req, TerminalRequest.key, stamp, NativeDrain.issueMode, stepless]
  have submitted : s.native.drain.permitsFleet s.fleet (.base (.terminal (.submit id))) q.fleet .original := by
    refine ⟨fun i x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, candidate⟩ effect queued
      cases kind <;> try cases queued
      have condition : (decide (id = candidate ∧ (fleet s).finalRequests candidate = none) &&
          ((fleet q).finalRequests candidate).any (fun q => decide (q.key.issue = i))) = true := by
        change (if (decide (id = candidate ∧ (fleet s).finalRequests candidate = none) &&
          ((fleet q).finalRequests candidate).any (fun q => decide (q.key.issue = i))) then _ else none) =
          some effect at queued
        split at queued
        · assumption
        · cases queued
      have thisId : id = candidate :=
        (of_decide_eq_true (Bool.and_eq_true_iff.mp condition).1).1
      subst candidate
      have thisIssue : key.issue = i := by
        rw [nextRequest] at condition
        exact of_decide_eq_true (Bool.and_eq_true_iff.mp condition).2
      subst i
      have computed : effect = stamp := Option.some.inj (queued.symm.trans queuedStamp)
      subst effect
      exact ⟨rfl, noStamp, row, found, activeStamp⟩
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  have exactStamp : (q.native.drain.rows key.issue).effects (.terminalRequest, id) = some stamp := by
    have drainQ : q.native.drain = s.native.drain.afterFleet s.fleet
        (.base (.terminal (.submit id))) q.fleet := by
      change (s.native.captureFleet s.fleet (.base (.terminal (.submit id))) q.fleet).drain = _
      simp [RuleRunner.NativeState.captureFleet, configured]
    rw [drainQ]
    change (NativeDrain.captureQueue s.native.drain s.fleet q.fleet (.base (.terminal (.submit id)))
      key.issue (.terminalRequest, id)).orElse _ = some stamp
    rw [queuedStamp]
    rfl
  have controlQ : q.native.drain.control key.issue = none := by
    simpa [q, submit, answer, RuleRunner.NativeState.captureFleet, configured, NativeDrain.State.afterFleet] using control
  have activeQ : (q.native.drain.ledger q.fleet key.issue).activeAt row stamp := by
    simp [NativeDrain.State.ledger, NativeDrain.Ledger.activeAt, controlQ, atQ, NativeDrain.issueMode, stepless, stamp]
  have receiptQ : (q.native.drain.rows key.issue).receipts (.terminalRequest, id) = none := by
    simpa [q, submit, answer, RuleRunner.NativeState.captureFleet, configured, NativeDrain.State.afterFleet,
      NativeDrain.captureCommit] using noReceipt
  have dispositionQ : (q.native.drain.rows key.issue).dispositions (.terminalRequest, id) = none := by
    simpa [q, submit, answer, RuleRunner.NativeState.captureFleet, configured, NativeDrain.State.afterFleet] using noDisposition
  have committed : q.native.drain.permitsFleet q.fleet (.base (.terminal (.answer id))) t.fleet .original := by
    refine ⟨stopFramesModes (world s) key row actor found, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, candidate⟩ taken
      cases kind <;> try cases taken
      have thisId : id = candidate := by
        by_cases same : id = candidate
        · exact same
        · simp [NativeDrain.captureCommit, same] at taken
      subst candidate
      have thisIssue : key.issue = i := by
        change (decide (id = id ∧ q.fleet.fleet.finalReplies id = none ∧
            (fleet t).finalReplies id = some .committed) &&
          ((fleet q).finalRequests id).any (fun req => decide (req.key.issue = i))) = true at taken
        rw [pendingQ, reply, nextRequest] at taken
        exact of_decide_eq_true (Bool.and_eq_true_iff.mp taken).2
      subst i
      refine ⟨?_, fun _ => controlQ⟩
      intro effect read
      cases Option.some.inj (exactStamp.symm.trans read)
      exact ⟨row, found, Or.inl activeQ, receiptQ, dispositionQ, trivial⟩
  have nativeSub : TimedFleet.Step s.fleet .agent (.base (.terminal (.submit id))) q.fleet :=
    .base _ _ _ _ sub trivial trivial
  have nativeAck : TimedFleet.Step q.fleet .dispatch (.base (.terminal (.answer id))) t.fleet := by
    have frame : q.fleet.afterBase (.terminal (.answer id)) (fleet t) = t.fleet := by
      have payload : (fleet t).finalReplies id = some .committed := reply
      change q.fleet.afterBase (.terminal (.answer id)) (fleet t) = { q.fleet with fleet := fleet t }
      simp [TimedFleet.State.afterBase, payload] <;> rfl
    exact frame ▸ .base _ _ _ _ ack trivial trivial
  have submitPermit : rules.permitsDrainFleet s (.base (.terminal (.submit id))) q.fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [configured, mode]
    exact submitted
  have answerPermit : rules.permitsDrainFleet q (.base (.terminal (.answer id))) t.fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [qConfigured, mode]
    exact committed
  have start : RuleRunner.Step rules s .agent (.fleet (.base (.terminal (.submit id)))) q :=
    .fleet s (.native nativeSub) (by intro i attached; rw [unconfiguredMode] at attached; cases attached)
      untracked trivial (.inl parent)
      (by simpa [RuleRunner.Rules.permitsNativeFleet, configured] using normal)
      submitPermit
  have done : RuleRunner.Step rules q .dispatch (.fleet (.base (.terminal (.answer id)))) t :=
    .fleet q (.native nativeAck)
      (by intro i attached; change s.modeIssue = _ at attached; rw [unconfiguredMode] at attached; cases attached)
      untracked trivial (.inl parent)
      (by simpa [RuleRunner.Rules.permitsNativeFleet, qConfigured] using qNormal)
      answerPermit
  exact ⟨start, done, reply⟩

#print axioms terminalStopEdges

def releaseReservation (s : RuleRunner.State) (res : Admission.Reservation) : RuleRunner.State :=
  let a := (fleet s).admission
  let f := { s.fleet with fleet := (fleet s).applyAdmission { a with
    world := { a.world with daemon := { a.world.daemon with slots := a.world.daemon.slots.filter (· != res.key.issue) } }
    occupied := a.occupied.filter (fun held => held.key.issue != res.key.issue) } }
  { s with fleet := f, native := s.native.captureFleet s.fleet (.base (.admission (.release res.id))) f }

theorem releaseStoppedReservation (rules : Rules) (s : RuleRunner.State) (res : Admission.Reservation)
    (held : res ∈ (fleet s).occupied) (stopped : ∃ row, (world s).dispatch.issues res.key.issue = some row ∧
      row.key res.key.issue ≠ res.key) (unattached : s.modeIssue = none) (untracked : s.gap = none)
    (parent : rules.parent = .original) (limits : NativeTiming.Limits) (configured : s.native.limits = some limits)
    (ordinary : rules.allowsNormal s.native) (admission : rules.admission = .original) :
    RuleRunner.Step rules s .daemon (.fleet (.base (.admission (.release res.id)))) (releaseReservation s res) := by
  let label : TimedFleet.Event := .base (.admission (.release res.id))
  let t := releaseReservation s res
  obtain ⟨row, found, stale⟩ := stopped
  have edge : Fleet.Step (fleet s) .daemon (.admission (.release res.id)) (fleet t) :=
    .admission _ _ _ _ (.release _ res held (Or.inr ⟨row, found, Or.inl stale⟩)) trivial trivial
  have native : TimedFleet.Step s.fleet .daemon label t.fleet := .base _ _ _ _ edge trivial trivial
  have guard : rules.permitsNativeFleet s label t.fleet := by
    simpa [label, RuleRunner.Rules.permitsNativeFleet, configured, admission] using ordinary
  have drain : rules.permitsDrainFleet s label t.fleet := by
    simp only [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun _ x stored => ⟨x, stored, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ absent
      cases kind <;> cases absent
    · rintro _ ⟨kind, _⟩ absent
      cases kind <;> cases absent
  exact .fleet s (.native native) (by intro _ missing; rw [unattached] at missing; cases missing)
    untracked trivial (Or.inl parent) guard drain

#print axioms releaseStoppedReservation

end Engine.V7.Contracts.Proofs.R12a.StopContinuation
