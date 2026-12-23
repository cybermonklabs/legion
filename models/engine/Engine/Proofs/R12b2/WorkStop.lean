import Engine.Proofs.R12b2.ClockPolicy

namespace Engine.V7.Proofs.R12b2.WorkStop

open Engine.V6 Contracts TimedFleet FairContinuation
open Contracts.Proofs.R12b2 (appendNative)

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def request : TerminalRequest := .stop key (.person 0) 0 3
private def stamp : OpaqueModeDrain.Effect := ⟨21, .terminalRequest, .a2, 0⟩
private def addr : NativeDrain.Addr := (.terminalRequest, 21)
def stop : StopReceipt := ⟨key, .person 0, 1⟩
def submit : TimedFleet.Event := .base (.terminal (.submit 21))
def answer : TimedFleet.Event := .base (.terminal (.answer 21))

def submitted (s : RuleRunner.State) : RuleRunner.State :=
  let f := { s.fleet with fleet := { s.fleet.fleet with
    finalRequests := put s.fleet.fleet.finalRequests 21 (some request) } }
  { s with fleet := f, native := s.native.captureFleet s.fleet submit f }

noncomputable def stopped (s : RuleRunner.State) : RuleRunner.State :=
  let f := { s.fleet with fleet := { s.fleet.fleet with
    engine := { s.fleet.fleet.engine with world := (world s).stopFamily key row (.person 0) }
    finalReplies := put s.fleet.fleet.finalReplies 21 (some .committed) } }
  { s with fleet := f, native := s.native.captureFleet s.fleet answer f }

structure CanSubmit (s : RuleRunner.State) : Prop where
  configured : s.native.limits = some {}
  untracked : s.gap = none
  unattached : s.modeIssue = none
  unbuffered : s.native.pendingInput = none
  rowAt : (world s).dispatch.issues 0 = some row
  unused : (fleet s).finalRequests 21 = none
  blank : (s.native.drain.rows 0).effects addr = none
  currentMode : (s.native.drain.ledger s.fleet 0).activeAt row stamp

/-- The actual stop request is an agent input. It gets a native terminal
stamp before any Dispatch answer can consume it. -/
theorem submitStop (profile : Audit.Variant) (s : RuleRunner.State) (ready : CanSubmit s) :
    RuleRunner.Step { fleet := profile } s .agent (.fleet submit) (submitted s) := by
  let t := (submitted s).fleet
  have authorized : request.submittable (world s) :=
    ⟨row, ready.rowAt, rfl, rfl, rfl, by intro a h; cases h⟩
  have actual : TimedFleet.Step s.fleet .agent submit t :=
    .base s.fleet .agent (.terminal (.submit 21)) _
      (.terminal s.fleet.fleet .agent (.submit 21) _
        (.submit s.fleet.fleet.terminal 21 request ready.unused authorized) trivial) trivial trivial
  have native : ({ fleet := profile } : Rules).permitsNativeFleet s submit t := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [ready.configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, ready.unbuffered], trivial⟩
  have drain : ({ fleet := profile } : Rules).permitsDrainFleet s submit t := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [ready.configured]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      change (if decide (21 = id ∧ (fleet s).finalRequests id = none) &&
          (t.fleet.finalRequests id).any (fun req => decide (req.key.issue = i)) then _ else none) = some effect at queued
      by_cases atId : id = 21
      · subst id
        rw [ready.unused] at queued
        by_cases atIssue : i = 0
        · subst i
          have q : some stamp = some effect := by
            change ((NativeDrain.world s.fleet).dispatch.issues 0).map _ = some effect at queued
            rw [show (NativeDrain.world s.fleet).dispatch.issues 0 = some row from ready.rowAt] at queued
            exact queued
          cases Option.some.inj q
          exact ⟨rfl, ready.blank, row, ready.rowAt, ready.currentMode⟩
        · change (if decide ((0 : IssueId) = i) then _ else none) = some effect at queued
          simp [Ne.symm atIssue] at queued
      · simp [Ne.symm atId] at queued
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet s (.native actual) (by intro i h; rw [ready.unattached] at h; cases h) ready.untracked
    trivial (Or.inl rfl) native drain

structure CanAnswer (s : RuleRunner.State) : Prop where
  configured : s.native.limits = some {}
  untracked : s.gap = none
  unattached : s.modeIssue = none
  unbuffered : s.native.pendingInput = none
  rowAt : (world s).dispatch.issues 0 = some row
  noOther : ∀ i, i ≠ 0 → (world s).dispatch.issues i = none
  submitted : (fleet s).finalRequests 21 = some request
  unanswered : (fleet s).finalReplies 21 = none
  stamped : (s.native.drain.rows 0).effects addr = some stamp
  unreceived : (s.native.drain.rows 0).receipts addr = none
  undisposed : (s.native.drain.rows 0).dispositions addr = none
  currentMode : (s.native.drain.ledger s.fleet 0).activeAt row stamp

/-- The current mode and durable request authorize the actual stop commit.
The request does not fabricate the subsequent daemon stop-feed input. -/
theorem answerStop (profile : Audit.Variant) (s : RuleRunner.State) (ready : CanAnswer s) :
    RuleRunner.Step { fleet := profile } s .dispatch (.fleet answer) (stopped s) := by
  let t := (stopped s).fleet
  have commit : TerminalCommit request (world s) ((world s).stopFamily key row (.person 0)) :=
    .stop _ key (.person 0) 0 3 row ready.rowAt rfl (Or.inl rfl) rfl rfl (by intro a h; cases h)
  have actual : TimedFleet.Step s.fleet .dispatch answer t :=
    .base s.fleet .dispatch (.terminal (.answer 21)) _
      (.terminal s.fleet.fleet .dispatch (.answer 21) _
        (.accept s.fleet.fleet.terminal 21 request _ ready.submitted ready.unanswered commit) trivial) trivial trivial
  have native : ({ fleet := profile } : Rules).permitsNativeFleet s answer t := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [ready.configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, ready.unbuffered], trivial⟩
  have drain : ({ fleet := profile } : Rules).permitsDrainFleet s answer t := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [ready.configured]
    refine ⟨?_, ?_, ?_⟩
    · intro i x found
      by_cases atIssue : i = 0
      · subst i
        have atRow := Option.some.inj (ready.rowAt.symm.trans found)
        subst x
        exact ⟨row.withStop key (.person 0), rfl, rfl, rfl⟩
      · change (world s).dispatch.issues i = some x at found
        rw [ready.noOther i atIssue] at found
        cases found
    · rintro _ ⟨kind, _⟩ effect no; cases kind <;> cases no
    · rintro i ⟨kind, id⟩ consumed
      cases kind <;> try cases consumed
      by_cases atId : id = 21
      · subst id
        have atIssue : i = 0 := by
          simp [NativeDrain.captureCommit, answer, ready.submitted, ready.unanswered, request, t, stopped, put,
            TerminalRequest.key, eq_comm] at consumed
          exact consumed
        subst i
        refine ⟨?_, ?_⟩
        · intro effect found
          have exactStamp := Option.some.inj (ready.stamped.symm.trans found)
          subst effect
          exact ⟨row, ready.rowAt, Or.inl ready.currentMode, ready.unreceived, ready.undisposed, trivial⟩
        · change (s.native.drain.rows 0).effects addr = none → _
          rw [ready.stamped]
          intro impossible
          cases impossible
      · simp [NativeDrain.captureCommit, answer, Ne.symm atId] at consumed
  exact .fleet s (.native actual) (by intro i h; rw [ready.unattached] at h; cases h) ready.untracked
    trivial (Or.inl rfl) native drain

theorem stoppedIssues (s : RuleRunner.State) (onlyRoot : ∀ i, i ≠ 0 → (world s).dispatch.issues i = none)
    (i : IssueId) : (world (stopped s)).dispatch.issues i =
      put (fun _ => none) 0 (some (row.withStop key (.person 0))) i := by
  by_cases hit : i = 0
  · subst i; rfl
  · change ((world s).stopFamily key row (.person 0)).dispatch.issues i = _
    simp [World.stopFamily, put, key, hit, onlyRoot i hit]

#print axioms stoppedIssues

def stopBuffered (s : RuleRunner.State) : RuleRunner.State :=
  { s with native := s.native.ingest s.fleet.now (.stopFeed stop) }

def retired (profile : Audit.Variant) (s : RuleRunner.State) : RuleRunner.State :=
  let inbound := stopBuffered s
  { inbound with
    fleet := NativeTiming.applyStop inbound.fleet stop
    gap := ({ fleet := profile } : Rules).stopGap inbound
    native := { inbound.native with pendingInput := none } }

private theorem ordinaryInWorkPrefix (profile : Audit.Variant) (s : RuleRunner.State)
    (unbuffered : s.native.pendingInput = none) (event : RuleRunner.Event)
    (ordinary : ∀ id, event ≠ .redeliverReady id) :
    RuleRunner.NativeUrgency.permits { fleet := profile } s event := by
  have normal : ({ fleet := profile } : Rules).allowsNormal s.native := by
    simp [RuleRunner.Rules.allowsNormal, unbuffered]
  unfold RuleRunner.NativeUrgency.permits
  split
  · cases event <;> first | exact Or.inr (Or.inl normal) | exact (ordinary _ rfl).elim
  · exact Or.inr (Or.inl normal)

/-- Both arms can consume the same committed stop and retire the old attempts
through the real feed event. Slots and transport receipts are not removed here. -/
noncomputable def appendStop {cut : Nat} (profile : Audit.Variant) (p : Prefix { fleet := profile } cut)
    (submitReady : CanSubmit (p.state cut)) (answerReady : CanAnswer (submitted (p.state cut))) :
    Prefix { fleet := profile } (cut + 4) :=
  let s := p.state cut
  let submitCut := appendNative p .agent (.fleet submit) (submitted s) (submitStop profile s submitReady)
    (ordinaryInWorkPrefix profile s submitReady.unbuffered _ (by intro id impossible; cases impossible))
  have afterSubmit : submitCut.state (cut + 1) = submitted s := by
    simp [submitCut, appendNative, Contracts.Proofs.R12b2.appendCut, Nat.not_succ_le_self]
  let answeredCut := appendNative submitCut .dispatch (.fleet answer) (stopped (submitted s))
    (by rw [afterSubmit]; exact answerStop profile (submitted s) answerReady)
    (by
      rw [afterSubmit]
      exact ordinaryInWorkPrefix profile (submitted s) answerReady.unbuffered _ (by intro id impossible; cases impossible))
  have stoppedAt : answeredCut.state (cut + 1 + 1) = stopped (submitted s) := by
    simp [answeredCut, appendNative, Contracts.Proofs.R12b2.appendCut, Nat.not_succ_le_self]
  have empty := answerReady.unbuffered
  have stopQuiet : (stopped (submitted s)).native.pendingInput = none := empty
  let bufferedCut := appendNative answeredCut .daemon (.ingress (.stopFeed stop))
    (stopBuffered (stopped (submitted s)))
    (by rw [stoppedAt]; exact .ingress _ _ stopQuiet)
    (by rw [stoppedAt]; exact ordinaryInWorkPrefix profile _ stopQuiet _ (by intro id impossible; cases impossible))
  have bufferedAt : bufferedCut.state (cut + 1 + 1 + 1) = stopBuffered (stopped (submitted s)) := by
    simp [bufferedCut, appendNative, Contracts.Proofs.R12b2.appendCut, Nat.not_succ_le_self]
  appendNative bufferedCut .daemon (.applyStop stop) (retired profile (stopped (submitted s)))
    (by rw [bufferedAt]; exact .applyStop _ _ rfl)
    (by
      rw [bufferedAt]
      unfold RuleRunner.NativeUrgency.permits
      split <;> exact Or.inr (Or.inr ⟨.stopFeed stop, rfl, rfl⟩))

private def slot : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩
def release : TimedFleet.Event := .base (.admission (.release 3))

def freed (s : RuleRunner.State) : RuleRunner.State :=
  let admission := s.fleet.fleet.admission
  let next : Admission.State := { admission with
    world := { admission.world with daemon := { admission.world.daemon with
      slots := admission.world.daemon.slots.filter (· != 0) } }
    occupied := admission.occupied.filter (fun r => r.key.issue != 0) }
  let f := s.fleet.afterBase (.admission (.release 3)) (s.fleet.fleet.applyAdmission next)
  { s with fleet := f, native := s.native.captureFleet s.fleet release f }

structure CanFree (s : RuleRunner.State) : Prop where
  configured : s.native.limits = some {}
  untracked : s.gap = none
  unattached : s.modeIssue = none
  unbuffered : s.native.pendingInput = none
  held : slot ∈ (fleet s).occupied
  stopped : (world s).dispatch.issues 0 = some (row.withStop key (.person 0))

theorem releaseStoppedSlot (profile : Audit.Variant) (s : RuleRunner.State) (ready : CanFree s) :
    RuleRunner.Step { fleet := profile } s .daemon (.fleet release) (freed s) := by
  let t := (freed s).fleet
  have why : (∃ refused, (fleet s).grantReplies slot.id = some (.refused refused)) ∨
      ∃ x, (world s).dispatch.issues slot.key.issue = some x ∧
        (x.key slot.key.issue ≠ slot.key ∨ x.row.status = .done ∨ x.row.status = .backlog ∨
          x.row.status = .icebox ∨ x.row.status = .triage) :=
    Or.inr ⟨_, ready.stopped, Or.inr (Or.inr (Or.inl rfl))⟩
  have move : TimedFleet.Step s.fleet .daemon release t :=
    .base s.fleet .daemon (.admission (.release 3)) _
      (.admission s.fleet.fleet .daemon (.release 3) _
        (.release s.fleet.fleet.admission slot ready.held why) trivial trivial) trivial trivial
  have native : ({ fleet := profile } : Rules).permitsNativeFleet s release t := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [ready.configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, ready.unbuffered], trivial⟩
  have drain : ({ fleet := profile } : Rules).permitsDrainFleet s release t := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [ready.configured]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet s (.native move) (by intro i h; rw [ready.unattached] at h; cases h) ready.untracked
    trivial (Or.inl rfl) native drain

def appendSlotRelease {cut : Nat} (profile : Audit.Variant) (p : Prefix { fleet := profile } cut)
    (ready : CanFree (p.state cut)) : Prefix { fleet := profile } (cut + 1) :=
  appendNative p .daemon (.fleet release) (freed (p.state cut))
    (releaseStoppedSlot profile (p.state cut) ready)
    (ordinaryInWorkPrefix profile (p.state cut) ready.unbuffered _ (by intro id h; cases h))

private def offerReply (before : RuleRunner.SenderState) (req : RuleRunner.RequestRef) : RuleRunner.SenderState :=
  { before with offered := put before.offered req (some ()) }

private def arriveReply (before : RuleRunner.SenderState) (req : RuleRunner.RequestRef) : RuleRunner.SenderState :=
  { before with arrived := put before.arrived req (some ()) }

private def receiveReply (before : RuleRunner.SenderState) (req : RuleRunner.RequestRef)
    (reply : RuleRunner.ReplyPayload) : RuleRunner.SenderState :=
  { before with
    reply := put before.reply req (some reply)
    offered := put before.offered req none
    arrived := put before.arrived req none
    expired := put before.expired req none }

/-- The sender delivers an existing durable answer on the real transport
lane. The step at `cut + 1` is the external arrival in the matching script. -/
def appendReceipt {cut : Nat} (profile : Audit.Variant) (p : Prefix { fleet := profile } cut)
    (req : RuleRunner.RequestRef) (reply : RuleRunner.ReplyPayload)
    (nonWork : ∀ id, req ≠ .work id) (recorded : RuleRunner.RequestRecorded (p.state cut) req)
    (durable : RuleRunner.DurableReply (p.state cut) req = some reply)
    (empty : (p.state cut).native.pendingInput = none)
    (fresh : (p.sender cut).reply req = none) (quiet : (p.sender cut).offered req = none)
    (unseen : (p.sender cut).arrived req = none) : Prefix { fleet := profile } (cut + 3) :=
  let s := p.state cut
  let offered := offerReply (p.sender cut) req
  let arrived := arriveReply offered req
  let recv := receiveReply arrived req reply
  have urge (action : RuleRunner.SenderAction) :
      RuleRunner.NativeUrgency.permits { fleet := profile } s (.sender action) :=
    ordinaryInWorkPrefix profile s empty _ (by intro id h; cases h)
  let p1 := Contracts.Proofs.R12b2.appendCut p .dispatch (.sender (.offer req)) (some (.offer req)) ⟨s, offered⟩
    ⟨rfl, ⟨rfl, .offer _ _ nonWork recorded (by rw [durable]; intro h; cases h) fresh quiet⟩, urge _⟩
  have atOffer : p1.state (cut + 1) = s ∧ p1.sender (cut + 1) = offered := by
    simp [p1, Contracts.Proofs.R12b2.appendCut, Nat.not_succ_le_self]
  let p2 := Contracts.Proofs.R12b2.appendCut p1 (RuleRunner.SenderOwner req) (.sender (.arrive req))
    (some (.arrive req)) ⟨s, arrived⟩ (by
      rw [atOffer.1, atOffer.2]
      exact ⟨rfl, ⟨rfl, .arrive _ _ nonWork (by simp [offered, offerReply, put]) unseen fresh⟩, urge _⟩)
  have atArrival : p2.state (cut + 1 + 1) = s ∧ p2.sender (cut + 1 + 1) = arrived := by
    simp [p2, Contracts.Proofs.R12b2.appendCut, Nat.not_succ_le_self]
  Contracts.Proofs.R12b2.appendCut p2 (RuleRunner.SenderOwner req) (.sender (.receive req))
    (some (.receive req)) ⟨s, recv⟩ (by
      rw [atArrival.1, atArrival.2]
      exact ⟨rfl, ⟨rfl, .receive arrived req reply nonWork recorded durable fresh
        (by simp [arrived, offered, arriveReply, offerReply, put])
        (by simp [arrived, arriveReply, put])⟩, urge _⟩)
private def grantRef : RuleRunner.RequestRef := .grant 3
private def terminalRef : RuleRunner.RequestRef := .terminal 21
private def grantReply : RuleRunner.ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def terminalReply : RuleRunner.ReplyPayload := .terminal .committed

structure StoppedTransport (s : RuleRunner.State) : Prop where
  grantRecorded : RuleRunner.RequestRecorded s grantRef
  grantDurable : RuleRunner.DurableReply s grantRef = some grantReply
  terminalRecorded : RuleRunner.RequestRecorded s terminalRef
  terminalDurable : RuleRunner.DurableReply s terminalRef = some terminalReply

private def collected (req : RuleRunner.RequestRef) (reply : RuleRunner.ReplyPayload) (before : RuleRunner.SenderState) :
    RuleRunner.SenderState := receiveReply (arriveReply (offerReply before req) req) req reply

def appendExit {cut : Nat} (profile : Audit.Variant) (p : Prefix { fleet := profile } cut)
    (ready : CanFree (p.state cut)) (transport : StoppedTransport (freed (p.state cut)))
    (initialSender : p.sender cut = {}) : Prefix { fleet := profile } (cut + 7) := by
  let freeCut := appendSlotRelease profile p ready
  let s := freed (p.state cut)
  have atRelease : freeCut.state (cut + 1) = s ∧ freeCut.sender (cut + 1) = {} := by
    simp [freeCut, appendSlotRelease, appendNative, Contracts.Proofs.R12b2.appendCut, s, initialSender,
      Nat.not_succ_le_self]
  have quiet : s.native.pendingInput = none := ready.unbuffered
  let grantCut := appendReceipt profile freeCut grantRef grantReply (by intro id h; cases h)
    (by rw [atRelease.1]; exact transport.grantRecorded)
    (by rw [atRelease.1]; exact transport.grantDurable)
    (by rw [atRelease.1]; exact quiet)
    (by rw [atRelease.2] <;> rfl)
    (by rw [atRelease.2] <;> rfl)
    (by rw [atRelease.2] <;> rfl)
  have atGrant : grantCut.state (cut + 1 + 3) = s ∧
      grantCut.sender (cut + 1 + 3) = collected grantRef grantReply {} := by
    simp [grantCut, appendReceipt, Contracts.Proofs.R12b2.appendCut, Nat.not_succ_le_self,
      collected, atRelease.1, atRelease.2]
  exact appendReceipt profile grantCut terminalRef terminalReply (by intro id h; cases h)
    (by rw [atGrant.1]; exact transport.terminalRecorded)
    (by rw [atGrant.1]; exact transport.terminalDurable)
    (by rw [atGrant.1]; exact quiet)
    (by rw [atGrant.2] <;> rfl)
    (by rw [atGrant.2] <;> rfl)
    (by rw [atGrant.2] <;> rfl)

#print axioms appendExit

#print axioms releaseStoppedSlot
#print axioms appendSlotRelease
#print axioms appendReceipt
#print axioms appendStop

#print axioms submitStop
#print axioms answerStop

end Engine.V7.Proofs.R12b2.WorkStop
