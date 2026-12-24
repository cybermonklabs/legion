import Engine.Proofs.R12a2.StartReceipt

namespace Engine.V7.Contracts.Proofs.R12a2.ReleaseRetry

open Engine.V6 TimedFleet RuleRunner

def startTicket (s : RuleRunner.State) (key : EscalationKey) : StartClock :=
  ⟨key, .architect, s.fleet.now + s.fleet.startLimit⟩

private def beginFleet (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) : TimedFleet.State :=
  let w := world s
  let daemon := { w.daemon with attempts := put w.daemon.attempts id (some ⟨key, .architect, .pending⟩) }
  let f := { s.fleet.fleet with engine := { s.fleet.fleet.engine with world := { w with daemon } } }
  { s.fleet with fleet := f, starts := put s.fleet.starts id (some (startTicket s key)) }

def allocated (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) : RuleRunner.State :=
  let t := beginFleet s key id
  { s with fleet := t, native := s.native.captureFleet s.fleet (.start key id) t }

structure RetryCut (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) (row : Issue) : Prop where
  configured : s.native.limits = some {}
  quiet : s.native.pendingInput = none
  ungapped : s.gap = none
  unattached : s.modeIssue = none
  queuePermit : Original.permitsCompetingStart s
  openRelease : (fleet s).startsOpen
  slot : (fleet s).hasAdmittedSlot key
  listedSlot : key.issue ∈ (world s).daemon.slots
  issue : (world s).dispatch.issues key.issue = some row
  current : key = row.key key.issue
  active : row.active
  unborn : (world s).daemon.attempts id = none
  noPriorTicket : (timed s).starts id = none
  unanswered : (timed s).results id = none
  noPriorEffect : (s.native.drain.rows key.issue).effects (.start, id) = none
  modeGuard : Original.permitsEpoch s.fleet key
  decider : nativeDeciderOwns s.native.drain s.fleet key
  idFresh : (world s).workerIdUnclaimed id
  openMode : (s.native.drain.ledger s.fleet key.issue).activeAt row
    ⟨id, .start, NativeDrain.issueMode row, row.modeEpoch⟩
  notWorking : ¬ LiveOrReplacing (world s) key
  notWaiting : ¬ (world s).openPersonWait key
  due : ((fleet s).engine.retries key |>.getD {}).nextAt ≤ s.fleet.now

private theorem queueStart {s : RuleRunner.State} {key id row} (cut : RetryCut s key id row) :
    s.native.drain.permitsFleet s.fleet (.start key id) (beginFleet s key id) .original := by
  let t := beginFleet s key id
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, j⟩ e authored
    cases kind <;> try cases authored
    change (if decide (id = j ∧ key.issue = i ∧ s.fleet.starts j = none) &&
        (t.starts j).any (fun ticket => decide (ticket.key = key)) then
      ((world s).dispatch.issues i).map (fun x => ⟨j, .start, NativeDrain.issueMode x, x.modeEpoch⟩)
      else none) = some e at authored
    split at authored
    · rename_i wrote
      change (decide (id = j ∧ key.issue = i ∧ s.fleet.starts j = none) &&
        (t.starts j).any (fun ticket => decide (ticket.key = key))) = true at wrote
      simp only [Bool.and_eq_true] at wrote
      have exactAddress := of_decide_eq_true wrote.1
      obtain ⟨idEq, issueEq, _⟩ := exactAddress
      subst j
      subst i
      rw [cut.issue] at authored
      have same : (⟨id, .start, NativeDrain.issueMode row, row.modeEpoch⟩ : OpaqueModeDrain.Effect) = e :=
        Option.some.inj authored
      subst e
      exact ⟨rfl, cut.noPriorEffect, row, cut.issue, cut.openMode⟩
    · cases authored
  · rintro _ ⟨kind, _⟩ impossible
    cases kind <;> cases impossible

/-- Retry uses the old admitted slot and a new addressed intent; neither a
new grant nor leftover effects at another attempt's address are consumed. -/
theorem retry {s : RuleRunner.State} {key id row} (cut : RetryCut s key id row) :
    RuleRunner.Step Original s .daemon (.fleet (.start key id)) (allocated s key id) := by
  let t := beginFleet s key id
  have move : TimedFleet.Step s.fleet .daemon (.start key id) t :=
    .start s.fleet key id _ (.engine _ _ _ _
      (.retryArchitect _ key id row s.fleet.now cut.issue cut.current cut.active cut.listedSlot
        cut.unborn cut.notWaiting cut.due) trivial ⟨cut.openRelease, cut.slot⟩)
      cut.due cut.notWorking cut.noPriorTicket cut.unanswered
  refine .fleet s (.native move) (by intro i absent; rw [cut.unattached] at absent; cases absent)
    cut.ungapped trivial (.inl rfl) ?_ ?_
  · simp only [Rules.permitsNativeFleet, cut.configured]
    exact ⟨by simp [Rules.allowsNormal, cut.quiet], cut.queuePermit, cut.modeGuard, .inl cut.decider, cut.idFresh⟩
  · rw [Rules.permitsDrainFleet, cut.configured]
    exact queueStart cut

private def timeoutFleet (s : RuleRunner.State) (id : SessionId) (ticket : StartClock) : TimedFleet.State :=
  { s.fleet with
    fleet := s.fleet.afterFailure id ticket .firstTurnTimedOut
    results := put s.fleet.results id (some (.timedOut s.fleet.now)) }

def timedOut (s : RuleRunner.State) (id : SessionId) (ticket : StartClock) : RuleRunner.State :=
  let t := timeoutFleet s id ticket
  { s with fleet := t, native := s.native.captureFleet s.fleet (.timeout id) t }

structure TimeoutCut (s : RuleRunner.State) (id : SessionId) (ticket : StartClock) : Prop where
  configured : s.native.limits = some {}
  quiet : s.native.pendingInput = none
  ungapped : s.gap = none
  unattached : s.modeIssue = none
  pending : s.fleet.pending id ticket
  sent : s.fleet.sent id = some ()
  noReady : ¬ s.protectedReady id
  due : ticket.dueAt ≤ s.fleet.now

/-- A sent retry without a ready response takes the real timed failure. A
timeout does not need an outside refusal or a planted result. -/
theorem timeout {s : RuleRunner.State} {id ticket} (cut : TimeoutCut s id ticket) :
    RuleRunner.Step Original s .daemon (.fleet (.timeout id)) (timedOut s id ticket) := by
  let t := timeoutFleet s id ticket
  have move : TimedFleet.Step s.fleet .daemon (.timeout id) t := .timeout s.fleet id ticket cut.pending cut.due
  refine .fleet s (.native move) (by intro i absent; rw [cut.unattached] at absent; cases absent)
    cut.ungapped trivial (.inl rfl) ?_ ?_
  · simp only [Rules.permitsNativeFleet, cut.configured]
    exact ⟨by simp [Rules.allowsNormal, cut.quiet], cut.sent, cut.noReady⟩
  · rw [Rules.permitsDrainFleet, cut.configured]
    refine ⟨fun _ row present => ⟨row, present, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible

#print axioms RetryCut
#print axioms TimeoutCut
#print axioms timedOut
#print axioms timeout

private def sendFleet (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) : TimedFleet.State :=
  let w := world s
  let daemon := { w.daemon with runtimeOutbox := put w.daemon.runtimeOutbox id (some key) }
  let f := { s.fleet.fleet with engine := { s.fleet.fleet.engine with world := { w with daemon } } }
  { s.fleet with fleet := f, sent := put s.fleet.sent id (some ()) }

def transmitted (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) : RuleRunner.State :=
  let t := sendFleet s key id
  { s with fleet := t, native := s.native.captureFleet s.fleet (.send id) t }

structure SendCut (s : RuleRunner.State) (id : SessionId) (ticket : StartClock) (row : Issue)
    (address : IssueId) : Prop where
  configured : s.native.limits = some {}
  quiet : s.native.pendingInput = none
  ungapped : s.gap = none
  unattached : s.modeIssue = none
  pending : s.fleet.pending id ticket
  architect : ticket.role = .architect
  root : ticket.key.issue = address
  issue : (world s).dispatch.issues ticket.key.issue = some row
  current : ticket.key = row.key ticket.key.issue
  active : row.active
  stepless : row.stepless = true
  openRelease : (fleet s).startsOpen
  epoch : Original.permitsEpoch s.fleet ticket.key
  intent : (s.native.drain.rows address).effects (.start, id) = some ⟨id, .start, .a2, 0⟩
  grantUnwritten : (s.native.drain.rows address).effects (.executionGrant, id) = none
  intentActive : (s.native.drain.ledger s.fleet address).activeAt row ⟨id, .start, .a2, 0⟩
  grantActive : (s.native.drain.ledger s.fleet address).activeAt row ⟨id, .executionGrant, .a2, 0⟩
  noReceipt : (s.native.drain.rows address).receipts (.start, id) = none
  noDisposition : (s.native.drain.rows address).dispositions (.start, id) = none

theorem send {s : RuleRunner.State} {id ticket row address} (cut : SendCut s id ticket row address) :
    RuleRunner.Step Original s .daemon (.fleet (.send id)) (transmitted s ticket.key id) := by
  let t := sendFleet s ticket.key id
  have prior : (world s).daemon.attempts id = some ⟨ticket.key, .architect, .pending⟩ := by
    have found := cut.pending.2.2
    rw [cut.architect] at found
    exact found
  have atRoot : (world s).dispatch.issues address = some row := cut.root ▸ cut.issue
  have sent : t.sent id = some () := by simp [t, sendFleet, put]
  have move : TimedFleet.Step s.fleet .daemon (.send id) t :=
    .send s.fleet id ticket _ cut.pending (.engine _ _ _ _
      (.engine _ _ _ _ (.sendStart _ id ⟨ticket.key, .architect, .pending⟩ row prior rfl cut.issue cut.current) rfl)
      trivial cut.openRelease)
  refine .fleet s (.native move) (by intro i absent; rw [cut.unattached] at absent; cases absent)
    cut.ungapped (.inl rfl) (.inl rfl) ?_ ?_
  · simp only [Rules.permitsNativeFleet, cut.configured]
    refine ⟨by simp [Rules.allowsNormal, cut.quiet], trivial, ?_⟩
    intro a found
    rw [prior] at found
    have exactAttempt := Option.some.inj found
    subst a
    exact ⟨.inl ⟨row, cut.issue, cut.current, cut.active⟩, cut.epoch⟩
  · rw [Rules.permitsDrainFleet, cut.configured]
    exact StartReceipt.send ⟨atRoot, rfl, cut.stepless⟩ cut.root prior sent cut.intent cut.grantUnwritten
      cut.intentActive cut.grantActive cut.noReceipt cut.noDisposition

#print axioms transmitted
#print axioms SendCut
#print axioms send

private theorem retryWritesIntent {s : RuleRunner.State} {key id row} (cut : RetryCut s key id row) :
    ((allocated s key id).native.drain.rows key.issue).effects (.start, id) =
      some ⟨id, .start, NativeDrain.issueMode row, row.modeEpoch⟩ := by
  let t := beginFleet s key id
  have ticket : t.starts id = some (startTicket s key) := by simp [t, beginFleet, put]
  have queued : NativeDrain.captureQueue s.native.drain s.fleet t (.start key id) key.issue (.start, id) =
      some ⟨id, .start, NativeDrain.issueMode row, row.modeEpoch⟩ := by
    change (if decide (id = id ∧ key.issue = key.issue ∧ s.fleet.starts id = none) &&
        (t.starts id).any (fun clock => decide (clock.key = key)) then
      ((NativeDrain.world s.fleet).dispatch.issues key.issue).map
        (fun x => (⟨id, .start, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = _
    have source : (NativeDrain.world s.fleet).dispatch.issues key.issue = some row := cut.issue
    rw [source]
    simp [cut.noPriorTicket, ticket, startTicket]
  change (((s.native.captureFleet s.fleet (.start key id) t).drain).rows key.issue).effects (.start, id) = _
  unfold NativeState.captureFleet
  rw [cut.configured]
  change (NativeDrain.captureQueue s.native.drain s.fleet t (.start key id) key.issue (.start, id)).orElse _ = _
  rw [queued]
  rfl

/-- Start and send are two consecutive moves in the ready gap. The send
uses the intent that its own preceding allocation wrote. -/
theorem retryThenSend {s : RuleRunner.State} {key id row address} (cut : RetryCut s key id row)
    (root : key.issue = address) (epochKey : key.epoch = 0) (a2 : row.stepless = true) (epoch : row.modeEpoch = 0)
    (grantFresh : (s.native.drain.rows address).effects (.executionGrant, id) = none)
    (noReceipt : (s.native.drain.rows address).receipts (.start, id) = none)
    (noDisposition : (s.native.drain.rows address).dispositions (.start, id) = none) :
    let t := allocated s key id
    RuleRunner.Step Original s .daemon (.fleet (.start key id)) t ∧
    RuleRunner.Step Original t .daemon (.fleet (.send id)) (transmitted t key id) := by
  let t := allocated s key id
  have mode : NativeDrain.issueMode row = .a2 := by simp [NativeDrain.issueMode, a2]
  have written : (t.native.drain.rows address).effects (.start, id) = some ⟨id, .start, .a2, 0⟩ := by
    have effect := retryWritesIntent cut
    rw [root, epoch, mode] at effect
    exact effect
  have captured : t.native.drain = s.native.drain.afterFleet s.fleet (.start key id) t.fleet := by
    simp [t, allocated, NativeState.captureFleet, cut.configured]
  have intentActive : (t.native.drain.ledger t.fleet address).activeAt row ⟨id, .start, .a2, 0⟩ := by
    have legal := cut.openMode
    rw [root, mode, epoch] at legal
    rw [captured]
    exact legal
  have available : (t.native.drain.rows address).effects (.executionGrant, id) = none := by
    rw [captured]
    exact grantFresh
  have unreceived : (t.native.drain.rows address).receipts (.start, id) = none := by
    rw [captured]
    exact noReceipt
  have undisposed : (t.native.drain.rows address).dispositions (.start, id) = none := by
    rw [captured]
    exact noDisposition
  have pending : t.fleet.pending id (startTicket s key) := by
    exact ⟨by simp [t, allocated, beginFleet, put], cut.unanswered, by simp [t, allocated, beginFleet, put, startTicket]⟩
  have service : SendCut t id (startTicket s key) row address :=
    ⟨cut.configured, cut.quiet, cut.ungapped, cut.unattached, pending, rfl, root, cut.issue,
      cut.current, cut.active, a2, cut.openRelease, Rules.permitsEpochZero _ _ _ epochKey, written,
      available, intentActive, intentActive, unreceived, undisposed⟩
  exact ⟨retry cut, send service⟩

#print axioms retryThenSend

theorem oldTicketsStaySettled {s : RuleRunner.State} {key : EscalationKey} {id : SessionId}
    (settled : ∀ j ticket, ¬ s.fleet.pending j ticket) :
    let t := transmitted (allocated s key id) key id
    ∀ j ticket, t.fleet.pending j ticket → t.fleet.sent j = some () := by
  intro t j ticket pending
  by_cases same : j = id
  · subst j
    change put _ id (some ()) id = some ()
    simp [put]
  have prior : s.fleet.pending j ticket := by
    rcases pending with ⟨written, result, found⟩
    change put s.fleet.starts id (some (startTicket s key)) j = some ticket at written
    change put (world s).daemon.attempts id (some ⟨key, .architect, .pending⟩) j =
      some ⟨ticket.key, ticket.role, .pending⟩ at found
    exact ⟨by simpa [put, same] using written, result, by simpa [put, same] using found⟩
  exact (settled j ticket prior).elim

theorem transmittedIsLive (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) :
    LiveOrReplacing (world (transmitted (allocated s key id) key id)) key := by
  refine ⟨id, ⟨key, .architect, .pending⟩, ?_, rfl, rfl, .inr rfl⟩
  change put (world s).daemon.attempts id (some ⟨key, .architect, .pending⟩) id = _
  simp [put]

theorem canReenterAfterSend {s : RuleRunner.State} {key : EscalationKey} {id : SessionId}
    (settled : ∀ j ticket, ¬ s.fleet.pending j ticket)
    (one : ∀ k, (fleet s).admission.wanted k → k = key)
    (noWork : ∀ i request, (world s).dispatch.work i request = none) :
    (timed (transmitted (allocated s key id) key id)).canPauseForRelease := by
  let t := transmitted (allocated s key id) key id
  right; right
  rintro (⟨j, ticket, pending, unsent, _⟩ | ⟨k, _, wanted, without, _⟩ |
    ⟨k, request, _, _, _, _, found, _, _⟩)
  · exact (by
      have sent : t.fleet.sent j = some () := oldTicketsStaySettled (id := id) settled j ticket pending
      rw [sent] at unsent
      cases unsent)
  · have fixed : k = key := one k wanted
    subst k
    exact without (transmittedIsLive s key id)
  · change (world s).dispatch.work k.issue request = some _ at found
    rw [noWork] at found
    cases found

#print axioms oldTicketsStaySettled
#print axioms transmittedIsLive
#print axioms canReenterAfterSend

theorem transmittedKeepsQueued {s : RuleRunner.State} {key id last queued}
    (ready : (fleet s).release = .ready last) (next : s.native.pendingRelease = some queued) :
    (transmitted (allocated s key id) key id).native.pendingRelease = some queued := by
  change s.fleet.fleet.release = .ready last at ready
  simp [transmitted, sendFleet, allocated, beginFleet, NativeState.captureFleet, NativeState.afterFleet, ready, next]

#print axioms transmittedKeepsQueued

theorem transmittedPending {s : RuleRunner.State} {key : EscalationKey} {id : SessionId}
    (fresh : s.fleet.results id = none) :
    let t := transmitted (allocated s key id) key id
    t.fleet.pending id (startTicket s key) ∧ t.fleet.sent id = some () := by
  refine ⟨⟨?_, fresh, ?_⟩, ?_⟩
  · change put s.fleet.starts id (some (startTicket s key)) id = _
    simp [put]
  · change put (world s).daemon.attempts id (some ⟨key, .architect, .pending⟩) id = _
    simp [put, startTicket]
  · change put s.fleet.sent id (some ()) id = _
    simp [put]

theorem expiredAttemptFrame (s : RuleRunner.State) (id : SessionId) (ticket : StartClock) :
    (world (timedOut s id ticket)).daemon.attempts =
      put (world s).daemon.attempts id (some ⟨ticket.key, ticket.role, .ended⟩) := rfl

theorem expiredRetryDue {s : RuleRunner.State} {id : SessionId} {ticket : StartClock}
    (architect : ticket.role = .architect) (cap : s.fleet.backoffCap ≤ 1) :
    ((fleet (timedOut s id ticket)).engine.retries ticket.key |>.getD {}).nextAt ≤ s.fleet.now + 1 := by
  change ((s.fleet.afterFailure id ticket .firstTurnTimedOut).engine.retries ticket.key |>.getD {}).nextAt ≤ _
  rw [TimedFleet.State.afterFailure]
  simp [architect, put, Retry.failed]
  omega

#print axioms startTicket
#print axioms transmittedPending
#print axioms expiredAttemptFrame
#print axioms expiredRetryDue

private theorem leavesDrainAddress {s : RuleRunner.State} {e : TimedFleet.Event} {t : TimedFleet.State}
    {i : IssueId} {a : NativeDrain.Addr}
    (noQueue : NativeDrain.captureQueue s.native.drain s.fleet t e i a = none)
    (noReceipt : NativeDrain.captureCommit s.fleet t e i a = false) :
    let before := s.native.drain.rows i
    let after := (s.native.captureFleet s.fleet e t).drain.rows i
    after.effects a = before.effects a ∧ after.receipts a = before.receipts a ∧
      after.dispositions a = before.dispositions a := by
  unfold NativeState.captureFleet
  split <;> simp [NativeDrain.State.afterFleet, noQueue, noReceipt]

theorem transmissionLeavesOtherDrain {s : RuleRunner.State} {key : EscalationKey} {id j : SessionId}
    (other : j ≠ id) (i : IssueId) (kind : OpaqueModeDrain.Kind) :
    let t := transmitted (allocated s key id) key id
    let a : NativeDrain.Addr := (kind, j)
    (t.native.drain.rows i).effects a = (s.native.drain.rows i).effects a ∧
    (t.native.drain.rows i).receipts a = (s.native.drain.rows i).receipts a ∧
    (t.native.drain.rows i).dispositions a = (s.native.drain.rows i).dispositions a := by
  let a : NativeDrain.Addr := (kind, j)
  let f := beginFleet s key id
  let next := allocated s key id
  let sent := sendFleet next key id
  have noStart : NativeDrain.captureQueue s.native.drain s.fleet f (.start key id) i a = none := by
    cases kind <;> try rfl
    change (if decide (id = j ∧ key.issue = i ∧ s.fleet.starts j = none) &&
        (f.starts j).any (fun clock => decide (clock.key = key)) then
      ((world s).dispatch.issues i).map (fun x => (⟨j, .start, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect))
      else none) = none
    simp [Ne.symm other]
  have noCommit : NativeDrain.captureCommit s.fleet f (.start key id) i a = false := by
    cases kind <;> rfl
  have noSend : NativeDrain.captureQueue next.native.drain next.fleet sent (.send id) i a = none := by
    cases kind <;> first | rfl | simp [a, NativeDrain.captureQueue, other]
  have noAck : NativeDrain.captureCommit next.fleet sent (.send id) i a = false := by
    cases kind <;> first | rfl | simp [a, NativeDrain.captureCommit, Ne.symm other]
  obtain ⟨startEffects, startReceipts, startDispositions⟩ := leavesDrainAddress noStart noCommit
  obtain ⟨sendEffects, sendReceipts, sendDispositions⟩ := leavesDrainAddress noSend noAck
  exact ⟨sendEffects.trans startEffects, sendReceipts.trans startReceipts, sendDispositions.trans startDispositions⟩

theorem transmissionKeepsControl (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) :
    (transmitted (allocated s key id) key id).native.drain.control = s.native.drain.control := by
  have keeps (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) :
      (s.native.captureFleet s.fleet e t).drain.control = s.native.drain.control := by
    unfold NativeState.captureFleet
    split <;> rfl
  exact (keeps (allocated s key id) (.send id) _).trans (keeps s (.start key id) _)

#print axioms transmissionLeavesOtherDrain
#print axioms transmissionKeepsControl

theorem expiredDrainUnchanged (s : RuleRunner.State) (id : Nat) (ticket : StartClock) :
    (timedOut s id ticket).native.drain = s.native.drain := by
  let t := timeoutFleet s id ticket
  have noQueue (i : IssueId) (a : NativeDrain.Addr) :
      NativeDrain.captureQueue s.native.drain s.fleet t (.timeout id) i a = none := by
    obtain ⟨kind, _⟩ := a
    cases kind <;> rfl
  have noCommit (i : IssueId) (a : NativeDrain.Addr) :
      NativeDrain.captureCommit s.fleet t (.timeout id) i a = false := by
    obtain ⟨kind, _⟩ := a
    cases kind <;> rfl
  change (if s.native.limits.isSome then s.native.drain.afterFleet s.fleet (.timeout id) t else s.native.drain) = _
  split
  · exact NativeDrain.afterFleetUnchanged (fun i a => ⟨noQueue i a, noCommit i a⟩)
  · rfl

#print axioms expiredDrainUnchanged

theorem allocatedKeepsBuffer (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) :
    (allocated s key id).native.pendingInput = s.native.pendingInput := rfl

theorem transmittedKeepsBuffer (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) :
    (transmitted s key id).native.pendingInput = s.native.pendingInput := rfl

#print axioms allocatedKeepsBuffer
#print axioms transmittedKeepsBuffer

#print axioms allocated
#print axioms retry

end Engine.V7.Contracts.Proofs.R12a2.ReleaseRetry
