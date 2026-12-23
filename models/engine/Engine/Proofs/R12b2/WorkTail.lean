import Engine.Proofs.R12b2.LateReport
import Engine.Proofs.R12b2.EmptyFleetServices
import Engine.Proofs.R12b2.ModeDutyFrame
import Engine.Proofs.R12b2.WorkerClockControls
import Engine.Proofs.R12b2.RetainedHistory

namespace Engine.V7.Proofs.R12b2.WorkTail

open Engine.V6 Contracts TimedFleet FairContinuation
open Contracts.Proofs.R12b2

inductive Case where
  | duplicate | report | heartbeat | retention

def Case.variant : Case → Bool → Audit.Variant
  | _, false => .original
  | .duplicate, true => .redeliversWorkerFirstTurn
  | .report, true => .acceptsUnapprovedLateReport
  | .heartbeat, true => .restartsWorkerProgressOnHeartbeat
  | .retention, true => .renudgesAfterRetention

def Case.rules (kind : Case) (fault : Bool) : Rules := { fleet := kind.variant fault }

def Case.cut : Case → Nat
  | .duplicate => 29
  | .report => 31
  | .heartbeat => 29
  | .retention => 35

noncomputable def tracePrefix (kind : Case) (fault : Bool) (merge : OpaqueMerge.State) : Prefix (kind.rules fault) kind.cut :=
  match kind, fault with
  | .duplicate, false => WorkerLaunch.duplicateOriginalSettledPrefix merge
  | .duplicate, true => WorkerLaunch.duplicateMutantSettledPrefix merge
  | .report, false => LateReport.reportOriginalSettledPrefix merge
  | .report, true => LateReport.reportMutantSettledPrefix merge
  | .heartbeat, false => WorkerClockControls.heartbeatOriginalSettledPrefix merge
  | .heartbeat, true => WorkerClockControls.heartbeatFaultSettledPrefix merge
  | .retention, fault => RetainedHistory.retentionSettledPrefix fault merge

private noncomputable def final (kind : Case) (fault : Bool) (merge : OpaqueMerge.State) : Cut :=
  let p := tracePrefix kind fault merge
  ⟨p.state kind.cut, p.sender kind.cut⟩

private def withClock (s : RuleRunner.State) (n : Nat) : RuleRunner.State :=
  { s with fleet := { s.fleet with now := s.fleet.now + n } }

noncomputable def view (kind : Case) (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) : Cut :=
  ⟨withClock (final kind fault merge).state n, (final kind fault merge).sender⟩

private def key : EscalationKey := ⟨0, 0⟩
private def root : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def stoppedRoot : Issue := root.withStop key (.person 0)
private def architect : Attempt := ⟨key, .architect, .ended⟩
private def worker : Attempt := ⟨key, .worker, .ended⟩
private def exitReport : AuthoredReport := ⟨key, 7, 10, .workReady, 0, WorkCommit.workKey, 5⟩

private theorem attempts (kind : Case) (fault : Bool) (merge : OpaqueMerge.State) (n id : Nat) :
    (world (view kind fault merge n).state).daemon.attempts id =
      put (put (fun _ => none) 3 (some architect)) 7 (some worker) id := by
  by_cases atArch : id = 3
  · subst id
    cases kind <;> cases fault <;> rfl
  · by_cases atWorker : id = 7
    · subst id
      cases kind <;> cases fault <;> rfl
    · let first := put (put (fun _ => none) 3 (some (⟨key, .architect, .pending⟩ : Attempt))) 3
        (some ⟨key, .architect, .running⟩)
      let ready := put (put first 7 (some ⟨key, .worker, .pending⟩)) 7 (some ⟨key, .worker, .running⟩)
      let beforeStop := match kind with | .report => put ready 7 (some worker) | _ => ready
      have blank : beforeStop id = none := by cases kind <;> simp [beforeStop, ready, first, put, atArch, atWorker]
      cases kind <;> cases fault <;>
        change (beforeStop id).map (fun a =>
          if NativeTiming.retires WorkStop.stop a then { a with phase := .ended } else a) = _ <;>
        rw [blank] <;> simp [put, atArch, atWorker]

private theorem issues (kind : Case) (fault : Bool) (merge : OpaqueMerge.State) (n i : Nat) :
    (world (view kind fault merge n).state).dispatch.issues i = put (fun _ => none) 0 (some stoppedRoot) i := by
  let source := WorkStop.submitted (match kind with
    | .duplicate => WorkerLaunch.duplicateEnd fault merge
    | .report => LateReport.reportEnd fault merge
    | .heartbeat => WorkerClockControls.heartbeatEnd fault merge
    | .retention => RetainedHistory.selectedEnd fault merge)
  have same : (world (view kind fault merge n).state).dispatch.issues =
      (world (WorkStop.stopped source)).dispatch.issues := by cases kind <;> cases fault <;> rfl
  rw [same]
  exact WorkStop.stoppedIssues source (fun j away => by
    cases kind <;> cases fault <;>
      change put (put (fun _ => none) 0 (some ({ row := ⟨.todo, true, ⟨1, 0⟩⟩ } : Issue))) 0 (some root) j = none <;>
      simp [put, away]) i

private theorem isEnded (kind : Case) (fault : Bool) (merge : OpaqueMerge.State) (n id : Nat) (a : Attempt)
    (found : (world (view kind fault merge n).state).daemon.attempts id = some a) : a.phase = .ended := by
  rw [attempts] at found
  unfold put at found
  split at found
  · cases found; rfl
  · split at found
    · cases found; rfl
    · cases found

private theorem noWorkerDecisions (kind : Case) (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (duty : DispatchDuty) :
    ¬ duty.effect.ready (world (view kind fault merge n).state) := by
  let w := world (view kind fault merge n).state
  cases duty with
  | deliver id =>
    rintro ⟨record, x, authored, found, epoch, _⟩
    cases kind with
    | duplicate => cases fault <;> cases authored
    | heartbeat => cases fault <;> cases authored
    | retention => cases fault <;> cases authored
    | report =>
      have saved : w.agents.reports id = put (fun _ => none) 5 (some exitReport) id := by cases fault <;> rfl
      change w.agents.reports id = some record at authored
      rw [saved] at authored
      unfold put at authored
      split at authored
      · cases authored
        change w.dispatch.issues 0 = some x at found
        rw [issues] at found
        have same := Option.some.inj found
        subst x
        cases epoch
      · cases authored
  | commit owed decision =>
    rintro ⟨_, _, _, _, _, _, written, _, blank, _⟩
    let recorded : AuthoredDecision := ⟨0, 3, key, 0, WorkCommit.workKey, WorkCommit.workRequest⟩
    have known : w.agents.decisions owed = put (fun _ => none) 9 (some recorded) owed := by
      cases kind <;> cases fault <;> rfl
    change w.agents.decisions owed = some decision at written
    rw [known] at written
    unfold put at written
    split at written
    · rename_i byId
      subst owed
      cases kind <;> cases fault <;> cases blank
    · cases written

private noncomputable def releasedFrom (kind : Case) (fault : Bool) (merge : OpaqueMerge.State) : RuleRunner.State :=
  match kind, fault with
  | .duplicate, false => (WorkerLaunch.duplicateOriginalRetiredPrefix merge).state 22
  | .duplicate, true => (WorkerLaunch.duplicateMutantRetiredPrefix merge).state 22
  | .report, false => (LateReport.reportOriginalRetiredPrefix merge).state 24
  | .report, true => (LateReport.reportMutantRetiredPrefix merge).state 24
  | .heartbeat, false => (WorkerClockControls.heartbeatOriginalRetiredPrefix merge).state 22
  | .heartbeat, true => (WorkerClockControls.heartbeatFaultRetiredPrefix merge).state 22
  | .retention, fault => (RetainedHistory.retentionRetiredPrefix fault merge).state 28

private theorem noChoice (kind : Case) (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (k : EscalationKey)
    (since : Nat) : ¬ (view kind fault merge n).state.native.choice.candidate k since := by
  let pre := releasedFrom kind fault merge
  let post := WorkStop.freed pre
  have captured : (view kind fault merge n).state.native.choice = pre.native.choice.capture pre.fleet post.fleet := by
    cases kind <;> cases fault <;> rfl
  have freedSlots : post.fleet.fleet.occupied = [] := by cases kind <;> cases fault <;> rfl
  have notIdle : ¬ NativeChoice.idleScope post.fleet k := by
    rintro ⟨_, hold, _⟩
    obtain ⟨_, occupied, _⟩ := hold
    rw [freedSlots] at occupied
    cases occupied
  rw [captured]
  rintro (⟨_, idle⟩ | ⟨ready, _⟩)
  · exact notIdle idle
  · exact notIdle ready.1

private theorem noDraining (kind : Case) (fault : Bool) (merge : OpaqueMerge.State) (n i : Nat) :
    let s := (view kind fault merge n).state
    let l := s.native.drain.ledger s.fleet i
    l.process ≠ .crashed ∧ ∀ old target, l.phase ≠ .draining old target := by
  dsimp only
  have control : (view kind fault merge n).state.native.drain.control i = none := by
    cases kind <;> cases fault <;> rfl
  unfold NativeDrain.State.ledger
  rw [control]
  generalize (NativeDrain.world (view kind fault merge n).state.fleet).dispatch.issues i = current
  cases current <;> exact ⟨(by intro h; cases h), (by intro _ _ h; cases h)⟩

private theorem noNativeWork (kind : Case) (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    NoQueuedNativeWork (view kind fault merge n).state := by
  let s := (view kind fault merge n).state
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, noChoice kind fault merge n,
    fun i => (noDraining kind fault merge n i).1, ?_⟩
  · constructor
    case attemptsEnded => exact isEnded kind fault merge n
    case noWorkOffer => exact noWorkerDecisions kind fault merge n
    case noOverdue => intro k since absent; cases kind <;> cases fault <;> cases absent
    case pendingSettled => intro k duty absent; cases kind <;> cases fault <;> cases absent
    case noCandidate =>
      intro i x route offer
      have found : (world s).dispatch.issues i = some x := offer.1.1
      rw [issues] at found
      unfold put at found
      split at found <;> cases found
      have status := offer.2.1
      cases route <;> simp [Admission.Issue.route, Issue.active, stoppedRoot, Issue.withStop, V3.IssueRow.edit] at status
    case noFailedChild =>
      intro parent retry _ openParent
      have noParent : (world s).dispatch.parents parent.child.issue = none := by
        cases kind <;> cases fault <;>
          change put (fun _ => none) 0 none parent.child.issue = none <;> simp [put]
      cases noParent.symm.trans openParent.1
    case noRelease =>
      intro r held
      cases kind <;> cases fault <;> cases held
    case grantsSettled =>
      intro id req sent blank
      by_cases same : id = 3
      · subst id
        cases kind <;> cases fault <;> cases blank
      · cases kind <;> cases fault <;>
          change put (fun _ => none) 3 (some (⟨3, key, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation)) id = some req at sent <;>
          simp [put, same] at sent
    case workSettled =>
      intro id req sent blank
      by_cases first : id = 11
      · subst id
        cases kind <;> cases fault <;> cases blank
      · by_cases second : id = 12
        · subst id
          cases kind
          · cases fault <;> cases sent
          · cases fault <;> cases blank
          · cases fault <;> cases sent
          · cases fault <;> cases sent
        · let common := put (fun _ => none) 11 (some WorkCommit.queuedDuty)
          let report := put common 12 (some (DispatchDuty.deliver 5))
          have row : (fleet s).workRequests id = (match kind with | .report => report | _ => common) id := by
            cases kind <;> cases fault <;> rfl
          change (fleet s).workRequests id = some req at sent
          rw [row] at sent
          cases kind <;> simp [common, report, put, first, second] at sent
    case terminalSettled =>
      intro id req sent blank
      by_cases expected : id = 21
      · subst id
        cases kind <;> cases fault <;> cases blank
      · cases kind <;> cases fault <;>
          change put (fun _ => none) 21 (some (.stop key (.person 0) 0 3 : TerminalRequest)) id = some req at sent <;>
          simp [put, expected] at sent
    all_goals cases kind <;> cases fault <;> intros <;> rfl
  all_goals cases kind <;> cases fault <;> first | (intros; rfl) | (intro h; cases h)

def Case.limits : Case → NativeTiming.Limits
  | .retention => RetainedHistory.limits
  | _ => {}

private theorem tick (kind : Case) (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    ComposedStep (kind.rules fault) (view kind fault merge n).state (view kind fault merge n).sender
      .daemon (.fleet .tick) none (view kind fault merge (n + 1)).state (view kind fault merge (n + 1)).sender := by
  let s := (view kind fault merge n).state
  let f : TimedFleet.State := { s.fleet with now := s.fleet.now + 1 }
  have configured : s.native.limits = some kind.limits := by cases kind <;> cases fault <;> rfl
  have buffered : s.native.pendingInput = none := by cases kind <;> cases fault <;> rfl
  have noPendingRelease : s.native.pendingRelease = none := by cases kind <;> cases fault <;> rfl
  have native : (kind.rules fault).permitsNativeFleet s .tick f := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, buffered], trivial⟩
  have drain : (kind.rules fault).permitsDrainFleet s .tick f := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [configured]
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  have frame : s.native.captureFleet s.fleet .tick f = s.native :=
    clockNativeFrame s _ configured noPendingRelease (fun id _ running => by
      cases isEnded kind fault merge n id _ running)
  have edge : RuleRunner.Step (kind.rules fault) s .daemon (.fleet .tick)
      { s with fleet := f, native := s.native.captureFleet s.fleet .tick f } :=
    .fleet s (.native (.tick _)) (by intro i h; cases kind <;> cases fault <;> cases h)
      (noNativeWork kind fault merge n).noGap trivial (Or.inl rfl) native drain
  rw [frame] at edge
  refine ⟨edge, rfl, ?_⟩
  have normal : (kind.rules fault).allowsNormal s.native := by
    unfold RuleRunner.Rules.allowsNormal
    rw [buffered]
    trivial
  cases kind <;> cases fault <;> exact Or.inr (Or.inl normal)

theorem workSettledTail (kind : Case) (fault : Bool) (merge : OpaqueMerge.State) :
    SettledCuts (kind.rules fault) (view kind fault merge) := by
  refine ⟨tick kind fault merge, fun n => Nat.lt_succ_self _, ?_, ?_, ?_, ?_, ?_⟩
  · intro n part selects need
    have empty : (fleet (view kind fault merge n).state).occupied = [] := by cases kind <;> cases fault <;> rfl
    let frame := noNativeWork kind fault merge n
    have profile : SettledProfile (kind.rules fault) := by
      cases kind <;> cases fault <;>
        first | exact ⟨Or.inl rfl, rfl, rfl⟩ | exact ⟨Or.inr (Or.inl rfl), rfl, rfl⟩ |
          exact ⟨Or.inr (Or.inr (Or.inl rfl)), rfl, rfl⟩ |
          exact ⟨Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl rfl))))), rfl, rfl⟩ |
          exact ⟨Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl rfl)))))))), rfl, rfl⟩
    exact noNeededNativeWithProfile profile _ frame
      (noSettledLaunchWithNoSlot profile frame.toNoQueuedFleetWork empty)
      (by intro id; cases kind <;> cases fault <;> rfl) need _
  · intro n selects need
    refine noScopedHandlerOutsideDrain _
      (fun i => (noDraining kind fault merge n i).2)
      (by intro old target h; cases kind <;> cases fault <;> cases h) ?_ need
    intro id decision h
    obtain ⟨⟨owe, row, _, _, found, _, active, _⟩, _⟩ := h
    change (world (view kind fault merge n).state).dispatch.issues decision.key.issue = some row at found
    rw [issues] at found
    unfold put at found
    split at found <;> cases found
    simp [Issue.active, stoppedRoot, Issue.withStop, V3.IssueRow.edit] at active
  · intro n part action _
    apply noSenderAfterSettlingNonWorkRequests
    · intro req
      by_cases grant : req = .grant 3
      · subst req; cases kind <;> cases fault <;> rfl
      by_cases terminal : req = .terminal 21
      · subst req; cases kind <;> cases fault <;> rfl
      cases kind <;> cases fault <;>
        change put (put (put (put (fun _ => none) (.grant 3) (some ())) (.grant 3) none)
          (.terminal 21) (some ())) (.terminal 21) none req = none <;> simp [put, grant, terminal]
    · intro req nonWork recorded blank
      cases req with
      | work id => exact nonWork id rfl
      | parent id => cases kind <;> cases fault <;> exact recorded rfl
      | grant id =>
        by_cases atId : id = 3
        · subst id; cases kind <;> cases fault <;> cases blank
        · cases kind <;> cases fault <;> apply recorded <;>
            change put (fun _ => none) 3 (some (⟨3, key, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation)) id = none <;>
            simp [put, atId]
      | terminal id =>
        by_cases atId : id = 21
        · subst id; cases kind <;> cases fault <;> cases blank
        · cases kind <;> cases fault <;> apply recorded <;>
            change put (fun _ => none) 21 (some (.stop key (.person 0) 0 3 : TerminalRequest)) id = none <;>
            simp [put, atId]
  · intro n duty attempt
    apply noOfferingWithoutArchitect
    intro k id current
    cases isEnded kind fault merge n id _ current.2
  · intro n ep h
    cases kind <;> cases fault <;> cases h

#print axioms workSettledTail
#print axioms tracePrefix

end Engine.V7.Proofs.R12b2.WorkTail
