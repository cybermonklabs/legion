import Engine.Proofs.R12b2.ClockPolicy

namespace Engine.V7.Proofs.R12b2.WorkStop

open Engine.V6 Contracts TimedFleet FairContinuation
open Contracts.Proofs.R12b2 (appendNative)

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def rowWithBasis (basis : CloseBasis) : Issue := { row with closeBasis := basis }
structure StopCommand where
  actor : StopActor := .person 0
  attempt : SessionId := 3

def request (cmd : StopCommand := {}) : TerminalRequest := .stop key cmd.actor 0 cmd.attempt

structure StopAuthority (s : RuleRunner.State) (cmd : StopCommand) (basis : CloseBasis := row.closeBasis) : Prop where
  permitted : (rowWithBasis basis).custody.authorizesStop cmd.actor
  current : ∀ a, cmd.actor = .architect a → (world s).currentArchitect key cmd.attempt

private theorem personAuthority (s : RuleRunner.State) (basis : CloseBasis) : StopAuthority s {} basis :=
  ⟨rfl, by intro _ h; cases h⟩
private def stamp : OpaqueModeDrain.Effect := ⟨21, .terminalRequest, .a2, 0⟩
private def addr : NativeDrain.Addr := (.terminalRequest, 21)
def stop (cmd : StopCommand := {}) : StopReceipt := ⟨key, cmd.actor, 1⟩
def submit : TimedFleet.Event := .base (.terminal (.submit 21))
def answer : TimedFleet.Event := .base (.terminal (.answer 21))

def submitted (s : RuleRunner.State) (cmd : StopCommand := {}) : RuleRunner.State :=
  let f := { s.fleet with fleet := { s.fleet.fleet with
    finalRequests := put s.fleet.fleet.finalRequests 21 (some (request cmd)) } }
  { s with fleet := f, native := s.native.captureFleet s.fleet submit f }

noncomputable def stopped (s : RuleRunner.State) (basis : CloseBasis := row.closeBasis)
    (cmd : StopCommand := {}) : RuleRunner.State :=
  let f := { s.fleet with fleet := { s.fleet.fleet with
    engine := { s.fleet.fleet.engine with world := (world s).stopFamily key (rowWithBasis basis) cmd.actor }
    finalReplies := put s.fleet.fleet.finalReplies 21 (some .committed) } }
  { s with fleet := f, native := s.native.captureFleet s.fleet answer f }

structure CanSubmit (s : RuleRunner.State) (basis : CloseBasis := row.closeBasis)
    (limits : NativeTiming.Limits := {}) : Prop where
  configured : s.native.limits = some limits
  untracked : s.gap = none
  unattached : s.modeIssue = none
  unbuffered : s.native.pendingInput = none
  rowAt : (world s).dispatch.issues 0 = some (rowWithBasis basis)
  unused : (fleet s).finalRequests 21 = none
  blank : (s.native.drain.rows 0).effects addr = none
  currentMode : (s.native.drain.ledger s.fleet 0).activeAt (rowWithBasis basis) stamp

/-- The actual stop request is an agent input. It gets a native terminal
stamp before any Dispatch answer can consume it. -/
private theorem submitStopFor (profile : Audit.Variant) (s : RuleRunner.State) {basis : CloseBasis}
    {limits : NativeTiming.Limits} {cmd : StopCommand} (ready : CanSubmit s basis limits)
    (authority : StopAuthority s cmd basis) :
    RuleRunner.Step { fleet := profile } s .agent (.fleet submit) (submitted s cmd) := by
  let t := (submitted s cmd).fleet
  have authorized : (request cmd).submittable (world s) :=
    ⟨rowWithBasis basis, ready.rowAt, rfl, authority.permitted, rfl, authority.current⟩
  have actual : TimedFleet.Step s.fleet .agent submit t :=
    .base s.fleet .agent (.terminal (.submit 21)) _
      (.terminal s.fleet.fleet .agent (.submit 21) _
        (.submit s.fleet.fleet.terminal 21 (request cmd) ready.unused authorized) trivial) trivial trivial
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
            rw [show (NativeDrain.world s.fleet).dispatch.issues 0 = some (rowWithBasis basis) from ready.rowAt] at queued
            exact queued
          cases Option.some.inj q
          exact ⟨rfl, ready.blank, rowWithBasis basis, ready.rowAt, ready.currentMode⟩
        · change (if decide ((0 : IssueId) = i) then _ else none) = some effect at queued
          simp [Ne.symm atIssue] at queued
      · simp [Ne.symm atId] at queued
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet s (.native actual) (by intro i h; rw [ready.unattached] at h; cases h) ready.untracked
    trivial (Or.inl rfl) native drain

structure CanAnswer (s : RuleRunner.State) (basis : CloseBasis := row.closeBasis)
    (limits : NativeTiming.Limits := {}) (cmd : StopCommand := {}) : Prop where
  configured : s.native.limits = some limits
  untracked : s.gap = none
  unattached : s.modeIssue = none
  unbuffered : s.native.pendingInput = none
  rowAt : (world s).dispatch.issues 0 = some (rowWithBasis basis)
  submitted : (fleet s).finalRequests 21 = some (request cmd)
  unanswered : (fleet s).finalReplies 21 = none
  stamped : (s.native.drain.rows 0).effects addr = some stamp
  unreceived : (s.native.drain.rows 0).receipts addr = none
  undisposed : (s.native.drain.rows 0).dispositions addr = none
  currentMode : (s.native.drain.ledger s.fleet 0).activeAt (rowWithBasis basis) stamp

/-- The current mode and durable request authorize the actual stop commit.
The request does not fabricate the subsequent daemon stop-feed input. -/
private theorem answerStopFor (profile : Audit.Variant) (s : RuleRunner.State) {basis : CloseBasis}
    {limits : NativeTiming.Limits} {cmd : StopCommand} (ready : CanAnswer s basis limits cmd)
    (authority : StopAuthority s cmd basis) :
    RuleRunner.Step { fleet := profile } s .dispatch (.fleet answer) (stopped s basis cmd) := by
  let t := (stopped s basis cmd).fleet
  let x := rowWithBasis basis
  have commit : TerminalCommit (request cmd) (world s) ((world s).stopFamily key x cmd.actor) :=
    .stop _ key cmd.actor 0 cmd.attempt x ready.rowAt rfl (Or.inl rfl) authority.permitted rfl authority.current
  have actual : TimedFleet.Step s.fleet .dispatch answer t :=
    .base s.fleet .dispatch (.terminal (.answer 21)) _
      (.terminal s.fleet.fleet .dispatch (.answer 21) _
        (.accept s.fleet.fleet.terminal 21 (request cmd) _ ready.submitted ready.unanswered commit) trivial) trivial trivial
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
        exact ⟨(rowWithBasis basis).withStop key cmd.actor, rfl, rfl, rfl⟩
      · change ∃ y, ((world s).stopFamily key (rowWithBasis basis) cmd.actor).dispatch.issues i = some y ∧
          y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless
        have other : i ≠ key.issue := atIssue
        simp only [World.stopFamily, put, ite_eq_right other]
        change (world s).dispatch.issues i = some x at found
        rw [found]
        by_cases descends : (world s).stopDescendant key.issue i = true
        · by_cases closed : x.row.status = .done
          · exact ⟨x, by rw [ite_eq_left descends]; exact congrArg some (ite_eq_left closed), rfl, rfl⟩
          · exact ⟨x.withStop (x.key i) cmd.actor,
              by rw [ite_eq_left descends]; exact congrArg some (ite_eq_right closed), rfl, rfl⟩
        · exact ⟨x, ite_eq_right descends, rfl, rfl⟩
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
          exact ⟨rowWithBasis basis, ready.rowAt, Or.inl ready.currentMode, ready.unreceived, ready.undisposed, trivial⟩
        · change (s.native.drain.rows 0).effects addr = none → _
          rw [ready.stamped]
          intro impossible
          cases impossible
      · simp [NativeDrain.captureCommit, answer, Ne.symm atId] at consumed
  exact .fleet s (.native actual) (by intro i h; rw [ready.unattached] at h; cases h) ready.untracked
    trivial (Or.inl rfl) native drain

theorem stoppedIssues (s : RuleRunner.State) (onlyRoot : ∀ i, i ≠ 0 → (world s).dispatch.issues i = none)
    (i : IssueId) (cmd : StopCommand := {}) : (world (stopped s (cmd := cmd))).dispatch.issues i =
      put (fun _ => none) 0 (some (row.withStop key cmd.actor)) i := by
  by_cases hit : i = 0
  · subst i; rfl
  · change ((world s).stopFamily key row cmd.actor).dispatch.issues i = _
    simp [World.stopFamily, put, key, hit, onlyRoot i hit]

#print axioms stoppedIssues

def stopBuffered (s : RuleRunner.State) (cmd : StopCommand := {}) : RuleRunner.State :=
  { s with native := s.native.ingest s.fleet.now (.stopFeed (stop cmd)) }

def retired (profile : Audit.Variant) (s : RuleRunner.State) (cmd : StopCommand := {}) : RuleRunner.State :=
  let inbound := stopBuffered s cmd
  { inbound with
    fleet := NativeTiming.applyStop inbound.fleet (stop cmd)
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
noncomputable def appendStopFor {cut : Nat} (profile : Audit.Variant) (p : Prefix { fleet := profile } cut)
    (cmd : StopCommand) {basis : CloseBasis} {limits : NativeTiming.Limits}
    (submitReady : CanSubmit (p.state cut) basis limits)
    (answerReady : CanAnswer (submitted (p.state cut) cmd) basis limits cmd)
    (submitAuthority : StopAuthority (p.state cut) cmd basis)
    (answerAuthority : StopAuthority (submitted (p.state cut) cmd) cmd basis) :
    Prefix { fleet := profile } (cut + 4) :=
  let s := p.state cut
  let submitCut := appendNative p .agent (.fleet submit) (submitted s cmd)
    (submitStopFor profile s submitReady submitAuthority)
    (ordinaryInWorkPrefix profile s submitReady.unbuffered _ (by intro id impossible; cases impossible))
  have afterSubmit : submitCut.state (cut + 1) = submitted s cmd := by
    simp [submitCut, appendNative, Contracts.Proofs.R12b2.appendCut, Nat.not_succ_le_self]
  let answeredCut := appendNative submitCut .dispatch (.fleet answer) (stopped (submitted s cmd) basis cmd)
    (by rw [afterSubmit]; exact answerStopFor profile (submitted s cmd) answerReady answerAuthority)
    (by
      rw [afterSubmit]
      exact ordinaryInWorkPrefix profile (submitted s cmd) answerReady.unbuffered _ (by intro id impossible; cases impossible))
  have stoppedAt : answeredCut.state (cut + 1 + 1) = stopped (submitted s cmd) basis cmd := by
    simp [answeredCut, appendNative, Contracts.Proofs.R12b2.appendCut, Nat.not_succ_le_self]
  have empty := answerReady.unbuffered
  have stopQuiet : (stopped (submitted s cmd) basis cmd).native.pendingInput = none := empty
  let bufferedCut := appendNative answeredCut .daemon (.ingress (.stopFeed (stop cmd)))
    (stopBuffered (stopped (submitted s cmd) basis cmd) cmd)
    (by rw [stoppedAt]; exact .ingress _ _ stopQuiet)
    (by rw [stoppedAt]; exact ordinaryInWorkPrefix profile _ stopQuiet _ (by intro id impossible; cases impossible))
  have bufferedAt : bufferedCut.state (cut + 1 + 1 + 1) = stopBuffered (stopped (submitted s cmd) basis cmd) cmd := by
    simp [bufferedCut, appendNative, Contracts.Proofs.R12b2.appendCut, Nat.not_succ_le_self]
  appendNative bufferedCut .daemon (.applyStop (stop cmd)) (retired profile (stopped (submitted s cmd) basis cmd) cmd)
    (by rw [bufferedAt]; exact .applyStop _ _ rfl)
    (by
      rw [bufferedAt]
      unfold RuleRunner.NativeUrgency.permits
      split <;> exact Or.inr (Or.inr ⟨.stopFeed (stop cmd), rfl, rfl⟩))

noncomputable def appendStop {cut : Nat} (profile : Audit.Variant) (p : Prefix { fleet := profile } cut)
    {basis : CloseBasis} {limits : NativeTiming.Limits} (submitReady : CanSubmit (p.state cut) basis limits)
    (answerReady : CanAnswer (submitted (p.state cut)) basis limits) :
    Prefix { fleet := profile } (cut + 4) :=
  appendStopFor profile p {} submitReady answerReady (personAuthority _ _) (personAuthority _ _)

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

structure CanFree (s : RuleRunner.State) (limits : NativeTiming.Limits := {}) : Prop where
  configured : s.native.limits = some limits
  untracked : s.gap = none
  unattached : s.modeIssue = none
  unbuffered : s.native.pendingInput = none
  held : slot ∈ (fleet s).occupied
  stopped : ∃ x, (world s).dispatch.issues 0 = some x ∧ x.row.status = .backlog

theorem releaseStoppedSlot (profile : Audit.Variant) (s : RuleRunner.State) {limits : NativeTiming.Limits}
    (ready : CanFree s limits) :
    RuleRunner.Step { fleet := profile } s .daemon (.fleet release) (freed s) := by
  let t := (freed s).fleet
  obtain ⟨x, found, backlog⟩ := ready.stopped
  have why : (∃ refused, (fleet s).grantReplies slot.id = some (.refused refused)) ∨
      ∃ x, (world s).dispatch.issues slot.key.issue = some x ∧
        (x.key slot.key.issue ≠ slot.key ∨ x.row.status = .done ∨ x.row.status = .backlog ∨
          x.row.status = .icebox ∨ x.row.status = .triage) :=
    Or.inr ⟨x, found, Or.inr (Or.inr (Or.inl backlog))⟩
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
    {limits : NativeTiming.Limits} (ready : CanFree (p.state cut) limits) : Prefix { fleet := profile } (cut + 1) :=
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
private def terminalRef (id : Nat) : RuleRunner.RequestRef := .terminal id
private def grantReply : RuleRunner.ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def terminalReply : RuleRunner.ReplyPayload := .terminal .committed

structure StoppedTransport (terminalId : Nat) (s : RuleRunner.State) : Prop where
  grantRecorded : RuleRunner.RequestRecorded s grantRef
  grantDurable : RuleRunner.DurableReply s grantRef = some grantReply
  terminalRecorded : RuleRunner.RequestRecorded s (terminalRef terminalId)
  terminalDurable : RuleRunner.DurableReply s (terminalRef terminalId) = some terminalReply

private def collected (req : RuleRunner.RequestRef) (reply : RuleRunner.ReplyPayload) (before : RuleRunner.SenderState) :
    RuleRunner.SenderState := receiveReply (arriveReply (offerReply before req) req) req reply

def appendExit {cut : Nat} (profile : Audit.Variant) (p : Prefix { fleet := profile } cut) (terminalId : Nat)
    {limits : NativeTiming.Limits} (ready : CanFree (p.state cut) limits)
    (transport : StoppedTransport terminalId (freed (p.state cut)))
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
  exact appendReceipt profile grantCut (terminalRef terminalId) terminalReply (by intro id h; cases h)
    (by rw [atGrant.1]; exact transport.terminalRecorded)
    (by rw [atGrant.1]; exact transport.terminalDurable)
    (by rw [atGrant.1]; exact quiet)
    (by rw [atGrant.2] <;> rfl)
    (by rw [atGrant.2] <;> rfl)
    (by rw [atGrant.2] <;> rfl)

theorem appendReceiptFrame {cut : Nat} (profile : Audit.Variant) (p : Prefix { fleet := profile } cut)
    (req : RuleRunner.RequestRef) (reply : RuleRunner.ReplyPayload)
    (nonWork : ∀ id, req ≠ .work id) (recorded : RuleRunner.RequestRecorded (p.state cut) req)
    (durable : RuleRunner.DurableReply (p.state cut) req = some reply)
    (empty : (p.state cut).native.pendingInput = none)
    (fresh : (p.sender cut).reply req = none) (quiet : (p.sender cut).offered req = none)
    (unseen : (p.sender cut).arrived req = none) {n : Nat} (early : n ≤ cut) :
    let q := appendReceipt profile p req reply nonWork recorded durable empty fresh quiet unseen
    q.state n = p.state n ∧ q.sender n = p.sender n := by
  dsimp only [appendReceipt]
  constructor
  · refine (Contracts.Proofs.R12b2.appendCutState _ _ (show n ≤ cut + 1 + 1 from by omega)).trans ?_
    refine (Contracts.Proofs.R12b2.appendCutState _ _ (show n ≤ cut + 1 from by omega)).trans ?_
    exact Contracts.Proofs.R12b2.appendCutState p _ early
  · refine (Contracts.Proofs.R12b2.appendCutSender _ _ (show n ≤ cut + 1 + 1 from by omega)).trans ?_
    refine (Contracts.Proofs.R12b2.appendCutSender _ _ (show n ≤ cut + 1 from by omega)).trans ?_
    exact Contracts.Proofs.R12b2.appendCutSender p _ early

#print axioms appendReceiptFrame

/-- Settlement appends actual edges and leaves every earlier cut intact. -/
theorem appendExitFrame {cut : Nat} (profile : Audit.Variant) (p : Prefix { fleet := profile } cut)
    (terminalId : Nat) {limits : NativeTiming.Limits} (ready : CanFree (p.state cut) limits)
    (transport : StoppedTransport terminalId (freed (p.state cut))) (initialSender : p.sender cut = {})
    {n : Nat} (early : n ≤ cut) :
    let q := appendExit profile p terminalId ready transport initialSender
    q.state n = p.state n ∧ q.sender n = p.sender n := by
  dsimp only [appendExit]
  constructor
  · refine (appendReceiptFrame profile _ _ _ _ _ _ _ _ _ _ (n := n) (by omega : n ≤ cut + 1 + 3)).1.trans ?_
    refine (appendReceiptFrame profile _ _ _ _ _ _ _ _ _ _ (n := n) (by omega : n ≤ cut + 1)).1.trans ?_
    exact Contracts.Proofs.R12b2.appendNativeState p _ _ early
  · refine (appendReceiptFrame profile _ _ _ _ _ _ _ _ _ _ (n := n) (by omega : n ≤ cut + 1 + 3)).2.trans ?_
    refine (appendReceiptFrame profile _ _ _ _ _ _ _ _ _ _ (n := n) (by omega : n ≤ cut + 1)).2.trans ?_
    exact Contracts.Proofs.R12b2.appendNativeSender p _ _ early

theorem appendStopFrame {cut : Nat} (profile : Audit.Variant) (p : Prefix { fleet := profile } cut)
    {basis : CloseBasis} {limits : NativeTiming.Limits} (submitReady : CanSubmit (p.state cut) basis limits)
    (answerReady : CanAnswer (submitted (p.state cut)) basis limits) {n : Nat} (early : n ≤ cut) :
    let q := appendStop profile p submitReady answerReady
    q.state n = p.state n ∧ q.sender n = p.sender n := by
  dsimp only [appendStop, appendStopFor]
  constructor
  · refine (Contracts.Proofs.R12b2.appendNativeState _ _ _ (show n ≤ cut + 1 + 1 + 1 from by omega)).trans ?_
    refine (Contracts.Proofs.R12b2.appendNativeState _ _ _ (show n ≤ cut + 1 + 1 from by omega)).trans ?_
    refine (Contracts.Proofs.R12b2.appendNativeState _ _ _ (show n ≤ cut + 1 from by omega)).trans ?_
    exact Contracts.Proofs.R12b2.appendNativeState p _ _ early
  · refine (Contracts.Proofs.R12b2.appendNativeSender _ _ _ (show n ≤ cut + 1 + 1 + 1 from by omega)).trans ?_
    refine (Contracts.Proofs.R12b2.appendNativeSender _ _ _ (show n ≤ cut + 1 + 1 from by omega)).trans ?_
    refine (Contracts.Proofs.R12b2.appendNativeSender _ _ _ (show n ≤ cut + 1 from by omega)).trans ?_
    exact Contracts.Proofs.R12b2.appendNativeSender p _ _ early

#print axioms appendExitFrame
#print axioms appendStopFrame

#print axioms appendExit

#print axioms releaseStoppedSlot
#print axioms appendSlotRelease
#print axioms appendReceipt
#print axioms appendStop

#print axioms submitStopFor
#print axioms answerStopFor
#print axioms appendStopFor

end Engine.V7.Proofs.R12b2.WorkStop
