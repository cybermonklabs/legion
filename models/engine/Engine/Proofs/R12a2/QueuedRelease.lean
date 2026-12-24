import Engine.NativeDrainControls
import Engine.Proofs.R12a2.Effects
import Engine.Proofs.R12a2.GrantMailbox
import Engine.Proofs.R12a2.StopCleanup
import Engine.Proofs.R12a2.CloseMail
import Engine.Proofs.R12a2.ReleaseSample
import Engine.Proofs.FairContinuation.Script
import Engine.Proofs.FairContinuation.Prefix
import Engine.Proofs.R12a2.ReleaseRetry
import Engine.Proofs.R12a2.ReleaseSampling
import Engine.Proofs.R12a2.SettledTail
import Engine.Proofs.R12a2.ReleaseQuietServices

namespace Engine.V7.Contracts.Proofs.R12a2

open Engine.V6 TimedFleet RuleRunner

private def actor : ReleaseActor := .operator 7
private def key : EscalationKey := ⟨0, 0⟩
private def ticket : StartClock := ⟨key, .architect, 1⟩
private def issue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def pending : Attempt := ⟨key, .architect, .pending⟩
private def skipsDrain : Rules := { fleet := .skipsReleaseDrain }

private def setRelease (s : TimedFleet.State) (release : Fleet.Release) (owner : Option ReleaseActor) :
    TimedFleet.State := { s with fleet := { s.fleet with release }, releaseActor := owner }
private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet e t }
private def starting (merge : OpaqueMerge.State) : RuleRunner.State := grantLaunchState merge 5
private def paused (merge : OpaqueMerge.State) :=
  let s := starting merge
  capture s (.beginRelease 1) (setRelease s.fleet (.active 1) (some actor))
private def queued (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := paused merge
  { s with native := { s.native with pendingRelease := some (2, actor) } }
private def finishing (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := queued merge
  { s with native := s.native.recordReleaseEnd s.fleet.fleet.release 1 }
private def reopened (merge : OpaqueMerge.State) :=
  let s := finishing merge
  capture s (.finishRelease 1) (setRelease s.fleet (.ready 1) none)
private def repaused (merge : OpaqueMerge.State) :=
  let s := reopened merge
  capture s (.beginRelease 2) (setRelease s.fleet (.active 2) (some actor))
private def sendTicket (s : RuleRunner.State) : RuleRunner.State :=
  let f := s.fleet
  let w := f.fleet.engine.world
  let w := { w with daemon := { w.daemon with runtimeOutbox := put w.daemon.runtimeOutbox 3 (some key) } }
  let next := { f.fleet with engine := { f.fleet.engine with world := w } }
  capture s (.send 3) { f with fleet := next, sent := put f.sent 3 (some ()) }
private def sent (merge : OpaqueMerge.State) : RuleRunner.State := sendTicket (reopened merge)

private theorem releaseFrame {s : RuleRunner.State} {e : TimedFleet.Event} {t : TimedFleet.State}
    (releaseOnly : (∃ episode, e = .beginRelease episode) ∨ (∃ episode, e = .finishRelease episode))
    (same : (NativeDrain.world t).dispatch = (world s).dispatch) :
    s.native.drain.permitsFleet s.fleet e t .original := by
  refine ⟨fun i x found => ⟨x, (congrArg (fun d : Dispatch => d.issues i) same).trans found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ impossible
    rcases releaseOnly with ⟨_, rfl⟩ | ⟨_, rfl⟩ <;> cases kind <;> cases impossible
  · rintro _ ⟨kind, _⟩ impossible
    rcases releaseOnly with ⟨_, rfl⟩ | ⟨_, rfl⟩ <;> cases kind <;> cases impossible

private theorem beginFirst (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (starting merge) .daemon (.fleet (.beginRelease 1)) (paused merge) :=
  .fleet _ (.native (.beginRelease _ 1 actor _ (Or.inr (Or.inl rfl)) (.releaseBegan _ 0 1 rfl (by decide))))
    (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, .inl ⟨rfl, .inl (by decide)⟩⟩ (releaseFrame (.inl ⟨1, rfl⟩) rfl)
private theorem finishFirst (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (finishing merge) .daemon (.fleet (.finishRelease 1)) (reopened merge) :=
  .fleet _ (.native (.finishRelease _ 1 actor _ rfl (.releaseFinished _ 1 rfl)))
    (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, rfl⟩ (releaseFrame (.inr ⟨1, rfl⟩) rfl)
private theorem beginSecond (merge : OpaqueMerge.State) :
    RuleRunner.Step skipsDrain (reopened merge) .daemon (.fleet (.beginRelease 2)) (repaused merge) :=
  .fleet _ (.skipsReleaseDrain _ 2 actor _ rfl (.releaseBegan _ 1 2 rfl (by decide)))
    (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, .inr ⟨actor, rfl, rfl⟩⟩ (releaseFrame (.inl ⟨2, rfl⟩) rfl)

private theorem sendOriginal (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (reopened merge) .daemon (.fleet (.send 3)) (sent merge) := by
  have cut : ReleaseRetry.SendCut (reopened merge) 3 ticket issue 0 := {
    configured := rfl
    quiet := rfl
    ungapped := rfl
    unattached := rfl
    pending := ⟨rfl, rfl, rfl⟩
    architect := rfl
    root := rfl
    issue := rfl
    current := rfl
    active := .inl rfl
    stepless := rfl
    openRelease := ⟨1, rfl⟩
    epoch := Rules.permitsEpochZero _ _ _ rfl
    intent := rfl
    grantUnwritten := rfl
    intentActive := ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
    grantActive := ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
    noReceipt := rfl
    noDisposition := rfl }
  exact ReleaseRetry.send cut

private def drainedPause (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := sent merge
  capture s (.beginRelease 2) (setRelease s.fleet (.active 2) (some actor))

private theorem queuedPauseAfterSend (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (sent merge) .daemon (.fleet (.beginRelease 2)) (drainedPause merge) := by
  let s := sent merge
  have drained : ¬ (timed s).unsentStartOwed := by
    rintro (⟨id, clock, pending, unsent, _⟩ | ⟨grantKey, _, wanted, noLive, _⟩ |
      ⟨workKey, request, item, _, _, _, present, _, _⟩)
    · by_cases same : id = 3
      · subst id; cases unsent
      · have written := pending.1
        change put (fun _ : SessionId => none) 3 (some ticket) id = some clock at written
        simp [put, same] at written
    · obtain ⟨_, reservation, member, keyEq, _, _⟩ := wanted
      change reservation ∈ [⟨3, key, ⟨1, 0⟩, .needsGrant⟩] at member
      rw [List.mem_singleton] at member
      subst reservation
      change key = grantKey at keyEq
      subst grantKey
      exact noLive ⟨3, pending, rfl, rfl, rfl, Or.inr rfl⟩
    · cases present
  exact .fleet _ (.native (.beginRelease _ 2 actor _ (.inr (.inr drained))
    (.releaseBegan _ 1 2 rfl (by decide)))) (by intro _ impossible; cases impossible)
    rfl trivial (.inl rfl) ⟨trivial, .inr ⟨actor, rfl, rfl⟩⟩ (releaseFrame (.inl ⟨2, rfl⟩) rfl)

/-- The original can consume the queued second pause after its actual send.
The mutant needs no such send; both retain the operator for episode 2. -/
theorem configuredSecondPauseAfterSend (merge : OpaqueMerge.State) :
    ∃ before good bad : RuleRunner.State,
      RuleRunner.Step Original before .daemon (.fleet (.send 3)) good ∧
      (∃ after, RuleRunner.Step Original good .daemon (.fleet (.beginRelease 2)) after ∧
        (fleet after).release = .active 2 ∧ (timed after).sent 3 = some ()) ∧
      RuleRunner.Step skipsDrain before .daemon (.fleet (.beginRelease 2)) bad ∧
      (fleet bad).release = .active 2 ∧ PendingStart bad 3 ticket :=
  ⟨reopened merge, sent merge, repaused merge, sendOriginal merge,
    ⟨drainedPause merge, queuedPauseAfterSend merge, rfl, rfl⟩,
    beginSecond merge, rfl, ⟨rfl, rfl, rfl, rfl⟩⟩

private def bufferReady (s : RuleRunner.State) : RuleRunner.State :=
  { s with native := s.native.ingest s.fleet.now (.ready 3) }

private def runningWorld (s : RuleRunner.State) : World :=
  let w := world s
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 3 (some { pending with phase := .running })
    architectAuthority := put w.daemon.architectAuthority key (some 3) } }

private def readyFleet (s : RuleRunner.State) : TimedFleet.State :=
  NativeTiming.acceptReady s.fleet 3 ticket (runningWorld s)

private def connected (s : RuleRunner.State) : RuleRunner.State :=
  let t := readyFleet s
  { s with fleet := t, native := { s.native.captureFleet s.fleet (.connected 3) t with pendingInput := none } }

private def readyAtPause (merge : OpaqueMerge.State) : RuleRunner.State := bufferReady (drainedPause merge)
private def connectedAtPause (merge : OpaqueMerge.State) : RuleRunner.State := connected (readyAtPause merge)

private theorem connectInSecondPause (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (readyAtPause merge) .daemon (.acceptReady 3) (connectedAtPause merge) := by
  let s := readyAtPause merge
  let f := readyFleet s
  have run : Move (world s) .daemon (.receiveRunning 3) (runningWorld s) :=
    .receiveRunning _ 3 pending issue rfl rfl rfl rfl rfl
  refine .acceptReady _ _ ticket _ rfl ⟨rfl, rfl, rfl⟩ rfl
    ⟨.inl ⟨issue, rfl, rfl, .inl rfl⟩, .inr (Rules.permitsEpochZero _ _ _ rfl)⟩
    (Nat.zero_lt_succ 0) run (by intro _ impossible; cases impossible) ?_
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ impossible
    cases kind <;> cases impossible
  · rintro i ⟨kind, id⟩ recorded
    cases kind <;> try cases recorded
    have atId : id = 3 := by
      by_cases same : id = 3
      · exact same
      · simp [NativeDrain.captureCommit, Ne.symm same] at recorded
    subst id
    have atIssue : i = 0 := by
      have result : f.results 3 = some (.running s.fleet.now) := rfl
      have prior : (NativeDrain.world s.fleet).daemon.attempts 3 = some pending := rfl
      have running : (NativeDrain.world f).daemon.attempts 3 = some { pending with phase := .running } := rfl
      change NativeDrain.captureCommit s.fleet f (.connected 3) i (.executionGrant, 3) = true at recorded
      simpa [NativeDrain.captureCommit, result, prior, running, pending, key, eq_comm] using recorded
    subst i
    refine ⟨?_, fun _ => rfl⟩
    intro effect found
    have fixed : (⟨3, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
    subst effect
    exact ⟨issue, rfl, .inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩

/-- The original's already-sent ticket can receive its raw ready during the
second pause; this does not require reopening starts during that pause. -/
theorem configuredReadyInSecondPause (merge : OpaqueMerge.State) :
    ∃ sentState pausedState pendingReady running : RuleRunner.State,
      RuleRunner.Step Original (reopened merge) .daemon (.fleet (.send 3)) sentState ∧
      RuleRunner.Step Original sentState .daemon (.fleet (.beginRelease 2)) pausedState ∧
      RuleRunner.Step Original pausedState .daemon (.ingress (.ready 3)) pendingReady ∧
      RuleRunner.Step Original pendingReady .daemon (.acceptReady 3) running ∧
      (fleet running).release = .active 2 ∧ (world running).currentArchitect key 3 ∧
      (timed (repaused merge)).sent 3 = none :=
  ⟨sent merge, drainedPause merge, readyAtPause merge, connectedAtPause merge, sendOriginal merge,
    queuedPauseAfterSend merge, .ingress _ _, connectInSecondPause merge, rfl, ⟨rfl, rfl⟩, rfl⟩

#print axioms configuredReadyInSecondPause

#print axioms configuredSecondPauseAfterSend

private def recordSecondEnd (s : RuleRunner.State) : RuleRunner.State :=
  { s with native := s.native.recordReleaseEnd s.fleet.fleet.release 2 }

private def completeSecond (s : RuleRunner.State) : RuleRunner.State :=
  let ended := recordSecondEnd s
  capture ended (.finishRelease 2) (setRelease ended.fleet (.ready 2) none)

private theorem secondMatchingEnd {rules : Rules} {s : RuleRunner.State}
    (parent : rules.parent = .original) (mode : rules.mode = .original)
    (active : (fleet s).release = .active 2) (owner : (timed s).releaseActor = some actor)
    (absent : s.modeIssue = none) (notGap : s.gap = none) (quiet : s.native.pendingInput = none)
    (configured : s.native.limits = some {}) :
    RuleRunner.Step rules s .daemon (.releaseEndInput 2) (recordSecondEnd s) ∧
    RuleRunner.Step rules (recordSecondEnd s) .daemon (.fleet (.finishRelease 2)) (completeSecond s) := by
  have recorded : (recordSecondEnd s).native.releaseEnds 2 = some () := by
    simp [recordSecondEnd, NativeState.recordReleaseEnd, active, put]
  have cfg : (recordSecondEnd s).native.limits = some {} := by
    simp [recordSecondEnd, NativeState.recordReleaseEnd, active, configured]
  have normal : rules.allowsNormal (recordSecondEnd s).native := by
    simp [Rules.allowsNormal, recordSecondEnd, NativeState.recordReleaseEnd, active, quiet]
  have modeFrame : (recordSecondEnd s).keepsModeAt (.fleet (.finishRelease 2)) (completeSecond s).fleet := by
    intro i attached
    change s.modeIssue = some i at attached
    rw [absent] at attached
    cases attached
  refine ⟨.releaseEndInput _ _, .fleet _ (.native (.finishRelease _ _ _ _ owner
    (.releaseFinished _ _ active))) modeFrame notGap trivial (.inl parent) ?_ ?_⟩
  · simp only [Rules.permitsNativeFleet, cfg]
    exact ⟨normal, recorded⟩
  · rw [Rules.permitsDrainFleet, cfg, mode]
    exact releaseFrame (.inr ⟨2, rfl⟩) rfl

/-- After the first divergent pause, both actual runtimes can take the same
next raw operator end. The good arm stays sent; the undrained arm's ticket
remains pending in the newly open gap. -/
theorem configuredSecondEndIsShared (merge : OpaqueMerge.State) :
    (RuleRunner.Step Original (drainedPause merge) .daemon (.releaseEndInput 2) (recordSecondEnd (drainedPause merge)) ∧
      RuleRunner.Step Original (recordSecondEnd (drainedPause merge)) .daemon (.fleet (.finishRelease 2))
        (completeSecond (drainedPause merge))) ∧
    (RuleRunner.Step skipsDrain (repaused merge) .daemon (.releaseEndInput 2) (recordSecondEnd (repaused merge)) ∧
      RuleRunner.Step skipsDrain (recordSecondEnd (repaused merge)) .daemon (.fleet (.finishRelease 2))
        (completeSecond (repaused merge))) ∧
    (timed (completeSecond (drainedPause merge))).sent 3 = some () ∧
    PendingStart (completeSecond (repaused merge)) 3 ticket :=
  ⟨secondMatchingEnd rfl rfl rfl rfl rfl rfl rfl rfl, secondMatchingEnd rfl rfl rfl rfl rfl rfl rfl rfl,
    rfl, ⟨rfl, rfl, rfl, rfl⟩⟩

#print axioms configuredSecondEndIsShared


private theorem sendAfterSecond (merge : OpaqueMerge.State) :
    RuleRunner.Step skipsDrain (completeSecond (repaused merge)) .daemon (.fleet (.send 3))
      (sendTicket (completeSecond (repaused merge))) := by
  let s := completeSecond (repaused merge)
  let t := (sendTicket s).fleet
  have move : TimedFleet.Step s.fleet .daemon (.send 3) t :=
    .send _ _ ticket _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 3 pending issue rfl rfl rfl rfl) rfl) trivial ⟨2, rfl⟩)
  refine .fleet _ (.native move) (by intro _ impossible; cases impossible) rfl (.inl rfl) (.inl rfl)
    ⟨trivial, rfl, ?_⟩ ?_
  · intro a found
    have same : pending = a := Option.some.inj found
    subst a
    exact ⟨Or.inl ⟨issue, rfl, rfl, Or.inl rfl⟩, Rules.permitsEpochZero _ _ _ rfl⟩
  · change s.native.drain.permitsFleet s.fleet (.send 3) t .original
    exact StartReceipt.send (x := issue) (key := key) ⟨rfl, rfl, rfl⟩ rfl rfl rfl
      rfl rfl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
      ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩ rfl rfl

theorem configuredUndrainedCanSendInNextGap (merge : OpaqueMerge.State) :
    ∃ later : RuleRunner.State,
      RuleRunner.Step skipsDrain (completeSecond (repaused merge)) .daemon (.fleet (.send 3)) later ∧
      (timed later).sent 3 = some () ∧ (timed later).now = 0 ∧ (fleet later).release = .ready 2 :=
  ⟨_, sendAfterSecond merge, rfl, rfl, rfl⟩

#print axioms configuredUndrainedCanSendInNextGap


private def secondLive (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  connected (bufferReady (if bad then sendTicket (completeSecond (repaused merge))
    else completeSecond (drainedPause merge)))

private theorem acceptReadyAfterSecond (merge : OpaqueMerge.State) (bad : Bool) :
    let rules := if bad then skipsDrain else Original
    let sentState := if bad then sendTicket (completeSecond (repaused merge)) else completeSecond (drainedPause merge)
    RuleRunner.Step rules sentState .daemon (.ingress (.ready 3)) (bufferReady sentState) ∧
    RuleRunner.Step rules (bufferReady sentState) .daemon (.acceptReady 3) (secondLive merge bad) := by
  cases bad <;>
    refine ⟨.ingress _ _, .acceptReady _ _ ticket _ rfl ⟨rfl, rfl, rfl⟩ rfl
      ⟨.inl ⟨issue, rfl, rfl, .inl rfl⟩, .inr (Rules.permitsEpochZero _ _ _ rfl)⟩
      (Nat.zero_lt_succ 0) (.receiveRunning _ 3 pending issue rfl rfl rfl rfl rfl)
      (by intro _ impossible; cases impossible) ?_⟩ <;>
    exact StartReceipt.ready (x := issue) (key := key) ⟨rfl, rfl, rfl⟩ rfl rfl rfl
      ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩ rfl rfl


/-- A real admitted ticket survives a release and the matching raw end.
The original sends in the gap; removing drain order starts the queued pause
with that same ticket still unsent. -/
theorem configuredUndrainedReleaseFork (merge : OpaqueMerge.State) :
    ∃ before gap good bad : RuleRunner.State,
      RuleRunner.Path Original (grantLaunchState merge 0) before ∧
      RuleRunner.Step Original before .daemon (.fleet (.finishRelease 1)) gap ∧
      (fleet gap).release = .ready 1 ∧ gap.native.pendingRelease = some (2, actor) ∧
      PendingStart gap 3 ticket ∧ (timed gap).current key ∧
      RuleRunner.Step Original gap .daemon (.fleet (.send 3)) good ∧ (timed good).sent 3 = some () ∧
      RuleRunner.Step skipsDrain gap .daemon (.fleet (.beginRelease 2)) bad ∧
      (fleet bad).release = .active 2 ∧ PendingStart bad 3 ticket := by
  refine ⟨finishing merge, reopened merge, sent merge, repaused merge, ?_, finishFirst merge, rfl, rfl,
    ⟨rfl, rfl, rfl, rfl⟩, ⟨issue, rfl, rfl, Or.inl rfl⟩, sendOriginal merge, rfl,
    beginSecond merge, rfl, ⟨rfl, rfl, rfl, rfl⟩⟩
  have reaches : RuleRunner.Path Original (grantLaunchState merge 0) (starting merge) :=
    .next (.next (.next (.next (.next .initial (grantLaunchStep merge 0 (by decide)))
      (grantLaunchStep merge 1 (by decide))) (grantLaunchStep merge 2 (by decide)))
      (grantLaunchStep merge 3 (by decide))) (grantLaunchStep merge 4 (by decide))
  exact .next (.next (.next reaches (beginFirst merge)) (.queueRelease _ 1 2 actor rfl (by decide) rfl))
    (.releaseEndInput _ 1)

private def queueNext (s : RuleRunner.State) (episode : Nat) : RuleRunner.State :=
  { s with native := { s.native with pendingRelease := some (episode + 1, actor) } }

private def ended (s : RuleRunner.State) (episode : Nat) : RuleRunner.State :=
  let q := queueNext s episode
  { q with native := q.native.recordReleaseEnd q.fleet.fleet.release episode }

private def gapAfter (s : RuleRunner.State) (episode : Nat) : RuleRunner.State :=
  let e := ended s episode
  capture e (.finishRelease episode) (setRelease e.fleet (.ready episode) none)

private def nextPause (s : RuleRunner.State) (episode : Nat) : RuleRunner.State :=
  let g := gapAfter s episode
  capture g (.beginRelease (episode + 1)) (setRelease g.fleet (.active (episode + 1)) (some actor))

private structure PauseFrame (s : RuleRunner.State) (episode : Nat) : Prop where
  active : (fleet s).release = .active episode
  owner : (timed s).releaseActor = some actor
  noQueue : s.native.pendingRelease = none
  limits : s.native.limits = some {}
  unattached : s.modeIssue = none
  ungapped : s.gap = none
  unbuffered : s.native.pendingInput = none
  pending : PendingStart s 3 ticket

private theorem pauseAdvances {s : RuleRunner.State} {episode : Nat} (h : PauseFrame s episode) :
    PauseFrame (nextPause s episode) (episode + 1) := by
  refine ⟨rfl, rfl, ?_, ?_, h.unattached, h.ungapped, ?_, h.pending⟩
  · simp [nextPause, gapAfter, ended, queueNext, capture, NativeState.captureFleet,
      NativeState.afterFleet, NativeState.recordReleaseEnd, setRelease, h.active]
  · simp [nextPause, gapAfter, ended, queueNext, capture, NativeState.captureFleet,
      NativeState.afterFleet, NativeState.recordReleaseEnd, setRelease, h.active, h.limits]
  · simp [nextPause, gapAfter, ended, queueNext, capture, NativeState.captureFleet,
      NativeState.afterFleet, NativeState.recordReleaseEnd, setRelease, h.active, h.unbuffered]

private theorem queueStep {s : RuleRunner.State} {episode : Nat} (h : PauseFrame s episode) :
    RuleRunner.Step skipsDrain s .daemon (.queueRelease (episode + 1) actor) (queueNext s episode) :=
  .queueRelease _ _ _ _ h.active (Nat.lt_succ_self _) h.noQueue

private theorem endInputStep (s : RuleRunner.State) (episode : Nat) :
    RuleRunner.Step skipsDrain (queueNext s episode) .daemon (.releaseEndInput episode) (ended s episode) :=
  .releaseEndInput _ _

private theorem finishStep {s : RuleRunner.State} {episode : Nat} (h : PauseFrame s episode) :
    RuleRunner.Step skipsDrain (ended s episode) .daemon (.fleet (.finishRelease episode)) (gapAfter s episode) := by
  have recorded : (ended s episode).native.releaseEnds episode = some () := by
    simp [ended, queueNext, NativeState.recordReleaseEnd, h.active, put]
  have native : skipsDrain.permitsNativeFleet (ended s episode) (.finishRelease episode) (gapAfter s episode).fleet := by
    have cfg : (ended s episode).native.limits = some {} := by
      simp [ended, queueNext, NativeState.recordReleaseEnd, h.active, h.limits]
    simp only [Rules.permitsNativeFleet, cfg]
    exact ⟨by simp [Rules.allowsNormal, ended, queueNext, NativeState.recordReleaseEnd, h.active, h.unbuffered], recorded⟩
  refine .fleet _ (.native (.finishRelease _ _ _ _ h.owner (.releaseFinished _ _ h.active)))
    (by intro i attached; change s.modeIssue = some i at attached; rw [h.unattached] at attached; cases attached)
    h.ungapped trivial (.inl rfl) native ?_
  have cfg : (ended s episode).native.limits = some {} := by
    simp [ended, queueNext, NativeState.recordReleaseEnd, h.active, h.limits]
  rw [Rules.permitsDrainFleet, cfg]
  exact releaseFrame (.inr ⟨episode, rfl⟩) rfl

private theorem pauseStep {s : RuleRunner.State} {episode : Nat} (h : PauseFrame s episode) :
    RuleRunner.Step skipsDrain (gapAfter s episode) .daemon (.fleet (.beginRelease (episode + 1)))
      (nextPause s episode) := by
  have queued : (gapAfter s episode).native.pendingRelease = some (episode + 1, actor) := by
    simp [gapAfter, ended, queueNext, capture, NativeState.captureFleet, NativeState.afterFleet,
      NativeState.recordReleaseEnd, setRelease, h.active]
  have cfg : (gapAfter s episode).native.limits = some {} := by
    simp [gapAfter, ended, queueNext, capture, NativeState.captureFleet, NativeState.afterFleet,
      NativeState.recordReleaseEnd, setRelease, h.active, h.limits]
  have quiet : (gapAfter s episode).native.pendingInput = none := by
    simp [gapAfter, ended, queueNext, capture, NativeState.captureFleet, NativeState.afterFleet,
      NativeState.recordReleaseEnd, setRelease, h.active, h.unbuffered]
  refine .fleet _ (.skipsReleaseDrain _ _ actor _ rfl (.releaseBegan _ _ _ rfl (Nat.lt_succ_self _)))
    (by intro i attached; change s.modeIssue = some i at attached; rw [h.unattached] at attached; cases attached)
    h.ungapped trivial (.inl rfl) ?_ ?_
  · simp only [Rules.permitsNativeFleet, cfg]
    exact ⟨by simp [Rules.allowsNormal, quiet], Or.inr ⟨actor, queued, rfl⟩⟩
  · rw [Rules.permitsDrainFleet, cfg]
    exact releaseFrame (.inl ⟨episode + 1, rfl⟩) rfl

private def elapsed (s : RuleRunner.State) : RuleRunner.State :=
  capture s .tick { s.fleet with now := s.fleet.now + 1 }

private theorem elapsedFrame {s : RuleRunner.State} {episode : Nat} (h : PauseFrame s episode) :
    PauseFrame (elapsed s) episode := by
  refine ⟨h.active, h.owner, ?_, h.limits, h.unattached, h.ungapped, h.unbuffered, h.pending⟩
  simp [elapsed, capture, NativeState.captureFleet, NativeState.afterFleet, h.noQueue]

private theorem elapsedStep {s : RuleRunner.State} {episode : Nat} (h : PauseFrame s episode) :
    RuleRunner.Step skipsDrain s .daemon (.fleet .tick) (elapsed s) := by
  refine .fleet _ (.native (.tick _))
    (by intro i attached; rw [h.unattached] at attached; cases attached)
    h.ungapped trivial (.inl rfl) ?_ ?_
  · simp only [Rules.permitsNativeFleet, h.limits]
    exact ⟨by simp [Rules.allowsNormal, h.unbuffered], trivial⟩
  · rw [Rules.permitsDrainFleet, h.limits]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible

private def repeats (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => repaused merge
  | n + 1 => nextPause (elapsed (repeats merge n)) (2 + n)

private theorem repeatsFrame (merge : OpaqueMerge.State) (n : Nat) : PauseFrame (repeats merge n) (2 + n) := by
  induction n with
  | zero => exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, ⟨rfl, rfl, rfl, rfl⟩⟩
  | succ n ih => exact pauseAdvances (elapsedFrame ih)

/-- The mutant can reopen and pause again arbitrarily often while the same
configured ticket stays pending. Each round advances the real clock and takes
its matching operator input. This does not yet discharge every other service. -/
theorem configuredRepeatedReleaseRounds (merge : OpaqueMerge.State) :
    ∃ active ticked queued marked gap : Nat → RuleRunner.State,
      active 0 = repaused merge ∧ ∀ n,
        (fleet (active n)).release = .active (2 + n) ∧
        PendingStart (active n) 3 ticket ∧ PendingStart (gap n) 3 ticket ∧
        RuleRunner.Step skipsDrain (active n) .daemon (.fleet .tick) (ticked n) ∧
        (timed (active (n + 1))).now = (timed (active n)).now + 1 ∧
        RuleRunner.Step skipsDrain (ticked n) .daemon (.queueRelease (3 + n) actor) (queued n) ∧
        RuleRunner.Step skipsDrain (queued n) .daemon (.releaseEndInput (2 + n)) (marked n) ∧
        RuleRunner.Step skipsDrain (marked n) .daemon (.fleet (.finishRelease (2 + n))) (gap n) ∧
        RuleRunner.Step skipsDrain (gap n) .daemon (.fleet (.beginRelease (3 + n))) (active (n + 1)) := by
  refine ⟨repeats merge, fun n => elapsed (repeats merge n),
    fun n => queueNext (elapsed (repeats merge n)) (2 + n),
    fun n => ended (elapsed (repeats merge n)) (2 + n),
    fun n => gapAfter (elapsed (repeats merge n)) (2 + n), rfl, ?_⟩
  intro n
  have h := repeatsFrame merge n
  have same : 3 + n = (2 + n) + 1 := by omega
  rw [same]
  have later := elapsedFrame h
  exact ⟨h.active, h.pending, later.pending, elapsedStep h, rfl, queueStep later,
    endInputStep _ _, finishStep later, pauseStep later⟩

private def roundState (merge : OpaqueMerge.State) (round phase : Nat) : RuleRunner.State :=
  let s := repeats merge round
  match phase with
  | 0 => s
  | 1 => elapsed s
  | 2 => queueNext (elapsed s) (2 + round)
  | 3 => ended (elapsed s) (2 + round)
  | _ => gapAfter (elapsed s) (2 + round)

private def roundEvent (round phase : Nat) : RuleRunner.Event :=
  match phase with
  | 0 => .fleet .tick
  | 1 => .queueRelease (2 + round + 1) actor
  | 2 => .releaseEndInput (2 + round)
  | 3 => .fleet (.finishRelease (2 + round))
  | _ => .fleet (.beginRelease (2 + round + 1))

private theorem phaseStep (merge : OpaqueMerge.State) (q j : Nat) (bounded : j < 5) (mail : SenderState) :
    ComposedStep skipsDrain (roundState merge q j) mail .daemon (roundEvent q j) none
      (roundState merge (if j + 1 = 5 then q + 1 else q) ((j + 1) % 5)) mail := by
  have pending := repeatsFrame merge q
  have after := elapsedFrame pending
  have ingressQuiet : (ended (elapsed (repeats merge q)) (2 + q)).native.pendingInput = none := by
    simp [ended, queueNext, NativeState.recordReleaseEnd, after.active, after.unbuffered]
  have gapQuiet : (gapAfter (elapsed (repeats merge q)) (2 + q)).native.pendingInput = none := by
    simp [gapAfter, ended, queueNext, capture, NativeState.captureFleet, NativeState.afterFleet,
      NativeState.recordReleaseEnd, setRelease, after.active, after.unbuffered]
  have normal {s t : RuleRunner.State} {e : RuleRunner.Event} {mail : SenderState}
      (step : RuleRunner.Step skipsDrain s .daemon e t) (quiet : s.native.pendingInput = none) :
      ComposedStep skipsDrain s mail .daemon e none t mail :=
    CloseMail.normalLocalStep step (by simp [Rules.allowsNormal, quiet])
  have cases5 : j = 0 ∨ j = 1 ∨ j = 2 ∨ j = 3 ∨ j = 4 := by omega
  rcases cases5 with rfl | rfl | rfl | rfl | rfl
  · exact normal (elapsedStep pending) pending.unbuffered
  · exact normal (queueStep after) after.unbuffered
  · exact normal (endInputStep _ _) after.unbuffered
  · exact normal (finishStep after) ingressQuiet
  · exact normal (pauseStep after) gapQuiet

private def settledGrantMail : SenderState := GrantMailbox.received 3 (.committed ⟨0, 2⟩)

private def repeatedRun (merge : OpaqueMerge.State) : Runner skipsDrain where
  state n := roundState merge (n / 5) (n % 5)
  event n := roundEvent (n / 5) (n % 5)
  owner _ := .daemon
  sender _ := settledGrantMail
  senderEvent _ := none
  valid n := by
    have bound : n % 5 < 5 := Nat.mod_lt _ (by decide)
    have div : (n + 1) / 5 = if n % 5 + 1 = 5 then n / 5 + 1 else n / 5 := by
      split <;> omega
    have modEq : (n + 1) % 5 = (n % 5 + 1) % 5 := by omega
    simpa only [Nat.not_lt_zero, ite_false, div, modEq] using
      phaseStep merge (n / 5) (n % 5) bound settledGrantMail

private theorem repeatedTime (merge : OpaqueMerge.State) (round : Nat) :
    (timed (repeats merge round)).now = (timed (repaused merge)).now + round := by
  induction round with
  | zero => rfl
  | succ n previous =>
    change (timed (repeats merge n)).now + 1 = (timed (repaused merge)).now + (n + 1)
    rw [previous, Nat.add_assoc]

private def transportView (s : RuleRunner.State) := (s.request, s.gap, DurableReply s)

private theorem roundTransport (merge : OpaqueMerge.State) (n : Nat) :
    transportView ((repeatedRun merge).state n) = transportView (repaused merge) := by
  have frozen (round : Nat) : transportView (repeats merge round) = transportView (repaused merge) := by
    induction round with
    | zero => rfl
    | succ q ih =>
      refine Eq.trans ?_ ih
      refine Prod.ext rfl (Prod.ext rfl ?_)
      funext req
      cases req <;> rfl
  let q := n / 5
  let j := n % 5
  have which : j = 0 ∨ j = 1 ∨ j = 2 ∨ j = 3 ∨ j = 4 := by dsimp [j]; omega
  change transportView (roundState merge q j) = _
  refine Eq.trans ?_ (frozen q)
  rcases which with h | h | h | h | h <;> rw [h] <;>
    refine Prod.ext rfl (Prod.ext rfl ?_) <;> funext req <;> cases req <;> rfl

private theorem repeatedEnvoy (merge : OpaqueMerge.State) : EnvoyService (repeatedRun merge) := by
  refine GrantMailbox.settledEnvoy _ ?_ ?_ ?_ ?_
  · intro n
    exact congrArg Prod.fst (roundTransport merge n)
  · intro n
    exact congrArg (fun x => x.2.1) (roundTransport merge n)
  · intro n req durable
    have same := congrArg (fun x => x.2.2 req) (roundTransport merge n)
    change DurableReply ((repeatedRun merge).state n) req = DurableReply (repaused merge) req at same
    rw [same] at durable
    cases req with
    | work id => exact (durable rfl).elim
    | terminal id => exact (durable rfl).elim
    | parent parent => exact (durable rfl).elim
    | grant id =>
      by_cases same : id = 3
      · subst id
        intro absent
        cases absent
      · have absent : DurableReply (repaused merge) (.grant id) = none := by
          change (put (fun _ : Nat => none) 3 (some (.committed ⟨0, 2⟩ : Admission.Reply)) id).map
            ReplyPayload.grant = none
          simp [put, same]
        exact (durable absent).elim
  · intro n req
    change put (put (fun _ : RequestRef => none) (.grant 3) (some ())) (.grant 3) none req = none
    by_cases same : req = .grant 3 <;> simp [put, same]

/-- The steady suffix begins with the real grant receipt already consumed;
the three composed mailbox edges specify precisely how to enter that suffix. -/
theorem repeatedReleaseMail (merge : OpaqueMerge.State) :
    EnvoyService (repeatedRun merge) ∧ (repeatedRun merge).sender 0 = settledGrantMail ∧
      ComposedStep skipsDrain (repaused merge) {} .dispatch (.sender (.offer (.grant 3)))
        (some (.offer (.grant 3))) (repaused merge) (GrantMailbox.offered 3) ∧
      ComposedStep skipsDrain (repaused merge) (GrantMailbox.offered 3) .daemon (.sender (.arrive (.grant 3)))
        (some (.arrive (.grant 3))) (repaused merge) (GrantMailbox.arrived 3) ∧
      ComposedStep skipsDrain (repaused merge) (GrantMailbox.arrived 3) .daemon (.sender (.receive (.grant 3)))
        (some (.receive (.grant 3))) (repaused merge) settledGrantMail :=
  ⟨repeatedEnvoy merge, rfl, GrantMailbox.settle (by intro absent; cases absent) rfl rfl⟩

#print axioms repeatedReleaseMail

private theorem startGuard {s t : RuleRunner.State} {part : Part} {id : SessionId}
    (configured : s.native.limits = some {})
    (closed : ¬ (fleet s).startsOpen ∨ ∃ episode, s.native.pendingRelease = some (episode, actor)) :
    ¬ RuleRunner.Step skipsDrain s part (.fleet (.send id)) t := by
  intro move
  have allowed {next : TimedFleet.State} (permits : skipsDrain.permitsNativeFleet s (.send id) next) :
      s.native.pendingRelease = none := by
    simp only [Rules.permitsNativeFleet, configured] at permits
    exact permits.2.1
  have gate {next : TimedFleet.State} (native : TimedFleet.Step s.fleet part (.send id) next) :
      (fleet s).startsOpen := by
    cases native
    cases ‹Fleet.Step _ _ _ _›
    exact ‹(fleet s).startsOpen›
  rcases closed with notOpen | ⟨ep, queued⟩
  · cases move with
    | fleet actual _ _ _ _ _ _ =>
      cases actual <;> first
      | exact notOpen (gate (by assumption))
      | cases ‹Audit.MovedParentEvent _ _ _ _›
    | admission actual _ _ _ _ _ _ =>
      cases actual with
      | native edge => exact notOpen (gate edge)
      | observed external => cases external
    | parent actual _ _ _ _ _ =>
      cases actual with
      | native edge _ => exact notOpen (gate edge)
      | observed external => cases external
  · have nonempty : s.native.pendingRelease ≠ none := by
      rw [queued]
      intro impossible
      cases impossible
    cases move <;> exact nonempty (allowed (by assumption))

private theorem roundStartFenced (merge : OpaqueMerge.State) (n : Nat) :
    (∀ part id t, ¬ RuleRunner.Step skipsDrain ((repeatedRun merge).state n) part (.fleet (.send id)) t) ∧
    (∀ part id t, ¬ RuleRunner.Step skipsDrain ((repeatedRun merge).state n) part (.gap (.fleet (.send id))) t) := by
  constructor
  · intro part id t
    let q := n / 5
    let j := n % 5
    have frame := repeatsFrame merge q
    have tickFrame := elapsedFrame frame
    have kept {s : RuleRunner.State} (active : (fleet s).release = .active (2 + q)) :
        ¬ (fleet s).startsOpen := by
      rintro ⟨_, ready⟩
      cases active.symm.trans ready
    have phases : j = 0 ∨ j = 1 ∨ j = 2 ∨ j = 3 ∨ j = 4 := by dsimp [j]; omega
    change ¬ RuleRunner.Step skipsDrain (roundState merge q j) part (.fleet (.send id)) t
    rcases phases with h | h | h | h | h <;> rw [h] <;> apply startGuard
    · exact frame.limits
    · exact .inl (kept frame.active)
    · exact tickFrame.limits
    · exact .inl (kept tickFrame.active)
    · exact tickFrame.limits
    · exact .inl (kept tickFrame.active)
    · simp [roundState, ended, queueNext, NativeState.recordReleaseEnd, tickFrame.active, tickFrame.limits]
    · exact .inl (kept tickFrame.active)
    · simp [roundState, gapAfter, ended, queueNext, capture, NativeState.captureFleet,
        NativeState.afterFleet, NativeState.recordReleaseEnd, setRelease, tickFrame.active, tickFrame.limits]
    · refine .inr ⟨2 + q + 1, ?_⟩
      simp [roundState, gapAfter, ended, queueNext, capture, NativeState.captureFleet,
        NativeState.afterFleet, NativeState.recordReleaseEnd, setRelease, tickFrame.active]
  · intro part id t move
    have off : ((repeatedRun merge).state n).gap = none :=
      congrArg (fun x => x.2.1) (roundTransport merge n)
    cases move
    have on := ‹((repeatedRun merge).state n).gap = some _›
    rw [off] at on
    cases on

/-- The pending send does not count as a recurring service opportunity: every
sample is either paused or has the mutant's competing-start guard closed. -/
theorem repeatedReleaseFencesSend (merge : OpaqueMerge.State) (id : SessionId) :
    Services (repeatedRun merge) .daemon (fun e => timedEvent e = some (.send id)) := by
  intro n recurrent
  obtain ⟨m, _, e, t, selected, move, _⟩ := recurrent n (Nat.le_refl _)
  have fences := roundStartFenced merge m
  have actual : RuleRunner.Step skipsDrain ((repeatedRun merge).state m) .daemon e t := by
    simpa only [Runner.policy, repeatedRun, Nat.not_lt_zero, ite_false] using move
  cases e <;> simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent,
    RuleRunner.EligibilityVerdict.event] at selected
  case fleet =>
    subst_vars
    exact (fences.1 _ _ _ actual).elim
  case gap =>
    have off : ((repeatedRun merge).state m).gap = none :=
      congrArg (fun x => x.2.1) (roundTransport merge m)
    cases actual <;> expose_names <;> rw [off] at tracked <;> cases tracked
  case dutyInput => cases ‹NativeDuties.Duty› <;> cases selected
  case duties =>
    cases ‹NativeDuties.Event› <;> first
    | cases selected
    | cases ‹NativeDuties.Duty› <;> cases selected

#print axioms repeatedReleaseFencesSend

private theorem gapRecordsPending {s : RuleRunner.State} {episode : Nat} (h : PauseFrame s episode) :
    (gapAfter s episode).native.releasePending 3 = some (episode, ticket) := by
  have cfg : (ended s episode).native.limits = some {} := by
    simp [ended, queueNext, NativeState.recordReleaseEnd, h.active, h.limits]
  change (match (ended s episode).native.limits, TimedFleet.Event.finishRelease episode with
    | some _, .finishRelease ep => fun id =>
      match (timed s).starts id, (timed s).sent id, (timed s).results id, (world s).daemon.attempts id with
      | some clock, none, none, some ⟨key, role, .pending⟩ =>
        if key = clock.key ∧ role = clock.role then some (ep, clock) else none
      | _, _, _, _ => none
    | _, _ => (ended s episode).native.releasePending) 3 = some (episode, ticket)
  rw [cfg]
  dsimp only
  obtain ⟨ticketAt, unsent, unanswered, attempt⟩ := h.pending
  rw [ticketAt, unsent, unanswered, attempt] <;> simp

private theorem queueExpiryRequires {rules : Rules} {s t : RuleRunner.State} {part id}
    (move : RuleRunner.Step rules s part (.queueExpired id) t) :
    (fleet s).startsOpen ∧ s.native.releasePending id = none := by
  cases move
  exact ⟨by assumption, (show s.native.releasePending id = none ∧ ¬ s.native.releaseDebt.issued id
    from by assumption).1⟩

/-- Advancing time cannot expire the same unsent ticket. During the pause the
release is closed; at each ready sample the completion saved the ticket. -/
theorem repeatedReleaseFencesExpiry (merge : OpaqueMerge.State) :
    Services (repeatedRun merge) .daemon (· = .queueExpired 3) := by
  intro n recurrent
  obtain ⟨m, _, e, t, rfl, move, _⟩ := recurrent n (Nat.le_refl _)
  have ⟨openRelease, notSaved⟩ := queueExpiryRequires move
  let q := m / 5
  let j := m % 5
  have frame := repeatsFrame merge q
  have tickFrame := elapsedFrame frame
  have phases : j = 0 ∨ j = 1 ∨ j = 2 ∨ j = 3 ∨ j = 4 := by dsimp [j]; omega
  have violates {s : RuleRunner.State} (active : (fleet s).release = .active (2 + q))
      (ready : (fleet s).startsOpen) : False := by
    obtain ⟨_, ready⟩ := ready
    cases active.symm.trans ready
  change (fleet (roundState merge q j)).startsOpen at openRelease
  change (roundState merge q j).native.releasePending 3 = none at notSaved
  rcases phases with atPhase | atPhase | atPhase | atPhase | atPhase
  all_goals rw [atPhase] at openRelease notSaved
  · exact (violates frame.active openRelease).elim
  · exact (violates tickFrame.active openRelease).elim
  · exact (violates tickFrame.active openRelease).elim
  · exact (violates tickFrame.active openRelease).elim
  · have bad := (gapRecordsPending tickFrame).symm.trans notSaved
    cases bad

#print axioms repeatedReleaseFencesExpiry

private theorem repeatedOperator (merge : OpaqueMerge.State) : ReleaseOperatorService (repeatedRun merge) := by
  intro n episode active noEnd
  let q := n / 5
  let j := n % 5
  change (fleet (roundState merge q j)).release = .active episode at active
  have frame := repeatsFrame merge q
  have phases : j = 0 ∨ j = 1 ∨ j = 2 ∨ j = 3 ∨ j = 4 := by dsimp [j]; omega
  have phaseBound : j ≤ 2 := by
    rcases phases with atPhase | atPhase | atPhase | atPhase | atPhase <;> try omega
    · have same : episode = 2 + q := by
        rw [atPhase] at active
        exact Fleet.Release.active.inj (active.symm.trans frame.active)
      subst episode
      have no : (roundState merge q 3).native.releaseEnds (2 + q) = none := by
        change (roundState merge q j).native.releaseEnds (2 + q) = none at noEnd
        rwa [atPhase] at noEnd
      have marked : (roundState merge q 3).native.releaseEnds (2 + q) = some () := by
        simp [roundState, ended, queueNext, NativeState.recordReleaseEnd, (elapsedFrame frame).active, put]
      rw [marked] at no
      cases no
    · rw [atPhase] at active
      cases active
  have same : episode = 2 + q := by
    rcases phases with atPhase | atPhase | atPhase | atPhase | atPhase <;> try omega
    all_goals
      rw [atPhase] at active
      exact Fleet.Release.active.inj (active.symm.trans frame.active)
  subst episode
  have div : (5 * q + 2) / 5 = q := by omega
  have modEq : (5 * q + 2) % 5 = 2 := by omega
  refine ⟨5 * q + 2, by dsimp [q, j] at *; omega, ?_, ?_⟩
  · change (fleet (roundState merge ((5 * q + 2) / 5) ((5 * q + 2) % 5))).release = .active (2 + q)
    rw [div, modEq]
    exact frame.active
  · change roundEvent ((5 * q + 2) / 5) ((5 * q + 2) % 5) = _
    rw [div, modEq] <;> rfl

private theorem repeatedSuffixClock (merge : OpaqueMerge.State) : ClockRuns (repeatedRun merge) := by
  intro n deadline
  let q := max n deadline
  refine ⟨5 * q, by dsimp [q]; have := Nat.le_max_left n deadline; omega, ?_⟩
  have div : 5 * q / 5 = q := by omega
  have modEq : 5 * q % 5 = 0 := by omega
  change deadline ≤ (timed (roundState merge (5 * q / 5) (5 * q % 5))).now
  rw [div, modEq]
  change deadline ≤ (timed (repeats merge q)).now
  rw [repeatedTime]
  have limit : deadline ≤ q := Nat.le_max_right _ _
  omega

/-- The exact mutant suffix has infinitely many matching completions and
real clock progress. The full control still requires sender and handler
service and a same-script original from a common prefix. -/
theorem repeatedReleaseClockAndInputs (merge : OpaqueMerge.State) :
    ∃ r : Runner skipsDrain, r.state 0 = repaused merge ∧ ClockRuns r ∧ ReleaseOperatorService r ∧
      (∀ n, PendingStart (r.state n) 3 ticket) ∧
      ∀ k, ∃ m ≥ k, ∃ episode, Seen r m (.finishRelease episode) := by
  refine ⟨repeatedRun merge, rfl, repeatedSuffixClock merge, repeatedOperator merge, ?_, ?_⟩
  · intro n
    have bound : n % 5 < 5 := by omega
    have frame := repeatsFrame merge (n / 5)
    have cases5 : n % 5 = 0 ∨ n % 5 = 1 ∨ n % 5 = 2 ∨ n % 5 = 3 ∨ n % 5 = 4 := by omega
    change PendingStart (roundState merge (n / 5) (n % 5)) 3 ticket
    rcases cases5 with h | h | h | h | h <;> rw [h] <;> exact frame.pending
  · intro k
    refine ⟨5 * k + 3, by omega, 2 + k, ?_⟩
    have div : (5 * k + 3) / 5 = k := by omega
    have modEq : (5 * k + 3) % 5 = 3 := by omega
    change timedEvent (roundEvent ((5 * k + 3) / 5) ((5 * k + 3) % 5)) = _
    rw [div, modEq] <;> rfl

private theorem everyRoundPhase (merge : OpaqueMerge.State) (n : Nat) {P : RuleRunner.State → Prop}
    (pick : ∀ q phase, phase < 5 → P (roundState merge q phase)) :
    P ((repeatedRun merge).state n) :=
  pick (n / 5) (n % 5) (Nat.mod_lt _ (by decide))

private theorem repeatedPending (merge : OpaqueMerge.State) (n : Nat) :
    PendingStart ((repeatedRun merge).state n) 3 ticket := by
  apply everyRoundPhase merge n (P := fun s => PendingStart s 3 ticket)
  intro q j bound
  have frame := repeatsFrame merge q
  have phases : j = 0 ∨ j = 1 ∨ j = 2 ∨ j = 3 ∨ j = 4 := by omega
  rcases phases with h | h | h | h | h <;> rw [h] <;> exact frame.pending

private theorem repeatedWorld (merge : OpaqueMerge.State) (n : Nat) :
    world ((repeatedRun merge).state n) = world (repaused merge) := by
  have frozen (q : Nat) : world (repeats merge q) = world (repaused merge) := by
    induction q with
    | zero => rfl
    | succ _ prior => exact prior
  apply everyRoundPhase merge n (P := fun s => world s = world (repaused merge))
  intro q j bound
  have phases : j = 0 ∨ j = 1 ∨ j = 2 ∨ j = 3 ∨ j = 4 := by omega
  rcases phases with h | h | h | h | h <;> rw [h] <;> exact frozen q

private theorem repeatedIssue (merge : OpaqueMerge.State) (n : Nat) :
    (world ((repeatedRun merge).state n)).dispatch.issues 0 = some issue := by
  rw [repeatedWorld]
  rfl

private theorem repeatedAttempt (merge : OpaqueMerge.State) (n id : Nat)
    (a : Attempt) (found : (world ((repeatedRun merge).state n)).daemon.attempts id = some a) :
    id = 3 ∧ a = pending := by
  rw [repeatedWorld] at found
  change put (fun _ : SessionId => none) 3 (some pending) id = some a at found
  by_cases fixed : id = 3
  · subst id
    exact ⟨rfl, (Option.some.inj found).symm⟩
  · simp [put, fixed] at found

private theorem noRepeatedReader (merge : OpaqueMerge.State) (n : Nat) (k : EscalationKey) (id : SessionId) :
    ¬ (world ((repeatedRun merge).state n)).currentArchitect k id := by
  rintro ⟨_, found⟩
  have same := (repeatedAttempt merge n id _ found).2
  cases same

private theorem repeatedNoRetirement {rules : Rules} (merge : OpaqueMerge.State) {n id}
    {t : RuleRunner.State}
    (move : RuleRunner.Step rules ((repeatedRun merge).state n) .daemon (.retireOlder id) t) : False := by
  cases move
  expose_names
  have eq := (repeatedAttempt merge n id _ found).2
  subst attempt
  have one := repeatedIssue merge n
  change (world ((repeatedRun merge).state n)).dispatch.issues 0 = some row at current
  have fixed := Option.some.inj (current.symm.trans one)
  subst row
  rcases older with differentEpoch | oldIncumbent
  · exact Nat.lt_irrefl 0 differentEpoch
  · cases oldIncumbent.2.1

private theorem flushChoiceCannotCreate {base : NativeChoice.State} {before after : TimedFleet.State}
    {k : EscalationKey} {since : Nat} (old : ¬ base.candidate k since)
    (noReader : ¬ NativeChoice.ready after k) : ¬ (base.capture before after).candidate k since := by
  rintro (⟨persisted, _⟩ | ⟨ready, _⟩)
  · exact old persisted
  · exact noReader ready

private theorem noBootChoice (merge : OpaqueMerge.State) (k : EscalationKey) (since n : Nat) (pre : n ≤ 5) :
    ¬ (grantLaunchState merge n).native.choice.candidate k since := by
  have noReader (j : Nat) (early : j < 5) : ¬ NativeChoice.ready (grantLaunchState merge j).fleet k := by
    rintro ⟨_, id, _, found⟩
    rcases j with _ | _ | _ | _ | _ | j <;> first | omega | cases found
  induction n with
  | zero => exact id
  | succ n ih =>
    have before := ih (by omega)
    rcases n with _ | _ | _ | _ | _ | n
    · exact flushChoiceCannotCreate before (noReader 1 (by decide))
    · exact flushChoiceCannotCreate before (noReader 2 (by decide))
    · exact flushChoiceCannotCreate before (noReader 3 (by decide))
    · exact flushChoiceCannotCreate before (noReader 4 (by decide))
    · exact before
    · omega

private theorem releaseCaptureKeepsChoice (s : RuleRunner.State) (t : TimedFleet.State) {e : TimedFleet.Event}
    (quiet : NativeChoice.observesFleet e = false) :
    (capture s e t).native.choice = s.native.choice := by
  cases configured : s.native.limits <;>
    simp [capture, NativeState.captureFleet, NativeState.afterFleet, configured, quiet]

private theorem releaseEndKeepsChoice (s : RuleRunner.State) (ep : Nat) :
    (ended s ep).native.choice = s.native.choice := by
  by_cases active : (fleet s).release = .active ep <;>
    simp [ended, queueNext, NativeState.recordReleaseEnd, active]

private theorem roundChoiceFrame (merge : OpaqueMerge.State) (n : Nat) :
    ((repeatedRun merge).state n).native.choice = (repaused merge).native.choice := by
  have tick (s : RuleRunner.State) : (elapsed s).native.choice = s.native.choice :=
    releaseCaptureKeepsChoice _ _ rfl
  have finish (s : RuleRunner.State) (ep : Nat) :
      (gapAfter s ep).native.choice = s.native.choice :=
    (releaseCaptureKeepsChoice (ended s ep) _ rfl).trans (releaseEndKeepsChoice s ep)
  have round (q : Nat) : (repeats merge q).native.choice = (repaused merge).native.choice := by
    induction q with
    | zero => rfl
    | succ q ih =>
      let s := repeats merge q
      change (nextPause (elapsed s) (2 + q)).native.choice = _
      unfold nextPause
      exact (releaseCaptureKeepsChoice (gapAfter (elapsed s) (2 + q)) _ rfl).trans
        ((finish _ _).trans ((tick s).trans ih))
  apply everyRoundPhase merge n (P := fun s => s.native.choice = (repaused merge).native.choice)
  intro q phase bound
  have which : phase = 0 ∨ phase = 1 ∨ phase = 2 ∨ phase = 3 ∨ phase = 4 := by omega
  rcases which with rfl | rfl | rfl | rfl | rfl
  · exact round q
  · exact (tick _).trans (round q)
  · exact (tick _).trans (round q)
  · exact (releaseEndKeepsChoice _ _).trans ((tick _).trans (round q))
  · exact (finish _ _).trans ((tick _).trans (round q))

private theorem repeatedNoChoice {rules : Rules} (merge : OpaqueMerge.State) {n k owed}
    {t : RuleRunner.State}
    (move : RuleRunner.Step rules ((repeatedRun merge).state n) .dispatch (.openChoice k owed) t) : False := by
  cases move
  expose_names
  have noCandidate : ¬ ((repeatedRun merge).state n).native.choice.candidate k since := by
    rw [roundChoiceFrame]
    exact noBootChoice merge k since 5 (by decide)
  exact noCandidate candidate

private theorem repeatedNoReplacement {rules : Rules} (merge : OpaqueMerge.State) {n owed attempt}
    {t : RuleRunner.State}
    (move : RuleRunner.Step rules ((repeatedRun merge).state n) .daemon (.replaceSilent owed attempt) t) : False := by
  cases move
  expose_names
  exact noRepeatedReader merge n _ _ architect

/-- These selectors never become enabled merely because the retained clock
runs out: the same pending row has no reader and its epoch stays current. -/
theorem repeatedReleaseReaderAndRetirementServices (merge : OpaqueMerge.State) :
    (∀ duty attempt, DutyService (repeatedRun merge) duty attempt) ∧
    (∀ key, Services (repeatedRun merge) .dispatch fun e => ∃ owed, e = .openChoice key owed) ∧
    (∀ id attempt, Services (repeatedRun merge) .daemon (· = .replaceSilent id attempt)) ∧
    (∀ attempt, Services (repeatedRun merge) .daemon (· = .retireOlder attempt)) := by
  refine ⟨?_, ?_, ?_, ?_⟩
  · intro duty attempt n repeated
    obtain ⟨m, _, ⟨next, f, z, moved, _⟩, _⟩ := repeated n (Nat.le_refl _)
    cases moved
    expose_names
    exact (noRepeatedReader merge m _ _ reader).elim
  · intro key n repeated
    obtain ⟨m, _, _, _, ⟨owed, rfl⟩, moved, _⟩ := repeated n (Nat.le_refl _)
    exact (repeatedNoChoice merge moved).elim
  · intro id attempt n repeated
    obtain ⟨m, _, _, _, rfl, moved, _⟩ := repeated n (Nat.le_refl _)
    exact (repeatedNoReplacement merge moved).elim
  · intro attempt n repeated
    obtain ⟨m, _, _, _, rfl, moved, _⟩ := repeated n (Nat.le_refl _)
    exact (repeatedNoRetirement merge moved).elim

#print axioms repeatedReleaseReaderAndRetirementServices

private theorem roundEpoch (merge : OpaqueMerge.State) (n episode : Nat)
    (active : (fleet ((repeatedRun merge).state n)).release = .active episode) : episode = 2 + n / 5 := by
  let q := n / 5
  let j := n % 5
  have frame := repeatsFrame merge q
  have phases : j = 0 ∨ j = 1 ∨ j = 2 ∨ j = 3 ∨ j = 4 := by dsimp [j]; omega
  change (fleet (roundState merge q j)).release = .active episode at active
  rcases phases with h | h | h | h | h <;> rw [h] at active
  · exact Fleet.Release.active.inj (active.symm.trans frame.active)
  · exact Fleet.Release.active.inj (active.symm.trans frame.active)
  · exact Fleet.Release.active.inj (active.symm.trans frame.active)
  · exact Fleet.Release.active.inj (active.symm.trans frame.active)
  · cases active

private theorem fleetCompletionRequiresEpisode {s next : TimedFleet.State} {part episode}
    (move : TimedFleet.Step s part (.finishRelease episode) next) : s.fleet.release = .active episode := by
  cases move
  cases ‹Fleet.Step _ _ _ _›
  assumption

private theorem repeatedFinishOnlyCurrent (merge : OpaqueMerge.State) {n episode : Nat} {e t}
    (selected : timedEvent e = some (.finishRelease episode))
    (move : RuleRunner.Step skipsDrain ((repeatedRun merge).state n) .daemon e t) :
    episode = 2 + n / 5 := by
  have scope : ∀ {f}, TimedFleet.Step ((repeatedRun merge).state n).fleet .daemon (.finishRelease episode) f →
      episode = 2 + n / 5 := fun actual => roundEpoch merge n episode (fleetCompletionRequiresEpisode actual)
  cases e <;> simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent,
    RuleRunner.EligibilityVerdict.event] at selected
  case fleet =>
    subst_vars
    cases move with
    | fleet actual _ _ _ _ _ _ =>
      cases actual with
      | native actual => exact scope actual
      | staleReleaseCompletion =>
        have wrongFault : skipsDrain.fleet = .staleReleaseCompletion := by assumption
        cases wrongFault
      | skipMovedParentReconciliation => cases ‹Audit.MovedParentEvent _ _ _ _›
    | admission actual _ _ _ _ _ _ =>
      cases actual with
      | native actual => exact scope actual
    | parent actual _ _ _ _ _ =>
      cases actual with
      | native actual _ => exact scope actual
  case gap =>
    have off : ((repeatedRun merge).state n).gap = none :=
      congrArg (fun x => x.2.1) (roundTransport merge n)
    cases move <;> expose_names <;> rw [off] at tracked <;> cases tracked
  case dutyInput => cases ‹NativeDuties.Duty› <;> cases selected
  case duties =>
    cases ‹NativeDuties.Event› <;> first | cases selected | cases ‹NativeDuties.Duty› <;> cases selected

/-- Each exact episode can remain selected only until its own real
completion. Endless releases do not give a recurring offer for an old end. -/
theorem repeatedReleaseCompletesOneEpisode (merge : OpaqueMerge.State) (ep : Nat) :
    Services (repeatedRun merge) .daemon (fun e => timedEvent e = some (.finishRelease ep)) := by
  intro n recurs
  obtain ⟨m, after, e, t, selected, moved, _⟩ := recurs (n + 5 * ep) (by omega)
  have uniform : (repeatedRun merge).originalUntil = 0 := rfl
  have actual : RuleRunner.Step skipsDrain ((repeatedRun merge).state m) .daemon e t := by
    simpa only [Runner.policy, uniform, Nat.not_lt_zero, ite_false] using moved
  have same := repeatedFinishOnlyCurrent merge selected actual
  omega

#print axioms repeatedReleaseCompletesOneEpisode

private theorem neverChoseSendOrCancel (merge : OpaqueMerge.State) (n : Nat) :
    (¬ Seen (repeatedRun merge) n (.send 3)) ∧
      ∀ i, (repeatedRun merge).event n ≠ .drain (.cancelStart i 3) := by
  let j := n % 5
  have phases : j = 0 ∨ j = 1 ∨ j = 2 ∨ j = 3 ∨ j = 4 := by dsimp [j]; omega
  change (¬ timedEvent (roundEvent (n / 5) j) = some (.send 3)) ∧
    ∀ i, roundEvent (n / 5) j ≠ .drain (.cancelStart i 3)
  rcases phases with h | h | h | h | h <;> rw [h] <;> exact
    ⟨(by intro bad; cases bad), (by intro _ bad; cases bad)⟩

/-- No suffix edge sends, replaces, cancels, or changes the mode of the
carried ticket. The suffix alone has no authoring edge, so its projection
defaults to epoch zero; a joined run must use its original authoring edge. -/
theorem repeatedReleaseKeepsExactTicket (merge : OpaqueMerge.State) (inputs : InputTrace) :
    ∀ n, ¬ StartSent (repeatedRun merge) n 3 key ∧
      ¬ StartNoLongerOwed (repeatedRun merge) (project (repeatedRun merge) inputs) n 3 key := by
  let r := repeatedRun merge
  have noOrigin : ¬ ∃ epoch, ∃ n candidate x, StartWritten r n 3 candidate ∧
      (world (r.state n)).dispatch.issues candidate.key.issue = some x ∧ x.modeEpoch = epoch := by
    rintro ⟨_, n, candidate, x, written, _, _⟩
    have missing := written.1
    rw [(repeatedPending merge n).1] at missing
    cases missing
  have mode : (project r inputs).attemptMode 3 = 0 := by
    classical
    change (if h : ∃ epoch, ∃ n candidate x, StartWritten r n 3 candidate ∧
      (world (r.state n)).dispatch.issues candidate.key.issue = some x ∧ x.modeEpoch = epoch
      then some (Classical.choose h) else none).getD 0 = 0
    rw [dite_eq_right noOrigin] <;> rfl
  intro n
  have known := repeatedIssue merge n
  refine ⟨fun sent => (neverChoseSendOrCancel merge n).1 sent.1, ?_⟩
  intro stale
  rcases stale with notCurrent | ⟨row, found, different⟩ | ⟨i, cancelled⟩
  · exact notCurrent ⟨issue, known, rfl, Or.inl rfl⟩
  · have same := Option.some.inj (known.symm.trans found)
    subst row
    exact different mode.symm
  · exact (neverChoseSendOrCancel merge n).2 i cancelled

#print axioms repeatedReleaseKeepsExactTicket

private def roundInput (round phase : Nat) : Option Input :=
  match phase with
  | 1 => some (.releaseQueued (2 + round + 1) actor)
  | 2 => some (.releaseEnd (2 + round))
  | _ => none

private def releaseScript : InputTrace where
  script n := roundInput (n / 5) (n % 5)
  arrival n := (roundInput (n / 5) (n % 5)).map (fun _ => n)
  limits := {}

private theorem releaseScriptAt (n : Nat) : releaseScript.at n = roundInput (n / 5) (n % 5) := by
  simp only [InputTrace.at, releaseScript]
  cases here : roundInput (n / 5) (n % 5) <;> simp [here]

private theorem relevantPhase (n : Nat) :
    n % 5 = 0 ∨ n % 5 = 1 ∨ n % 5 = 2 ∨ n % 5 = 3 ∨ n % 5 = 4 := by omega

private theorem beginHasQueue (merge : OpaqueMerge.State) (n episode : Nat)
    (begin : Seen (repeatedRun merge) n (.beginRelease episode)) :
    ∃ m < n, ∃ a, releaseScript.at m = some (.releaseQueued episode a) ∧
      ((repeatedRun merge).state n).native.pendingRelease = some (episode, a) ∧
      (timed ((repeatedRun merge).state (n + 1))).releaseActor = some a := by
  let q := n / 5
  have shown : timedEvent (roundEvent q (n % 5)) = some (.beginRelease episode) := begin
  have phase : n % 5 = 4 := by
    rcases relevantPhase n with h | h | h | h | h
    all_goals first
      | exact h
      | (rw [h] at shown; cases shown)
  have episodeEq : episode = 2 + q + 1 := by
    rw [phase] at shown
    exact TimedFleet.Event.beginRelease.inj (Option.some.inj shown).symm
  subst episode
  have earlier : 5 * q + 1 < n := by dsimp [q]; omega
  have div : (5 * q + 1) / 5 = q := by omega
  have remainder : (5 * q + 1) % 5 = 1 := by omega
  refine ⟨5 * q + 1, earlier, actor, ?_, ?_, ?_⟩
  · rw [releaseScriptAt, div, remainder] <;> rfl
  · change (roundState merge q (n % 5)).native.pendingRelease = _
    rw [phase]
    have before := elapsedFrame (repeatsFrame merge q)
    simp [roundState, gapAfter, ended, queueNext, capture, NativeState.captureFleet,
      NativeState.afterFleet, NativeState.recordReleaseEnd, setRelease, before.active]
  · have divNext : (n + 1) / 5 = q + 1 := by dsimp [q]; omega
    have modNext : (n + 1) % 5 = 0 := by omega
    change (timed (roundState merge ((n + 1) / 5) ((n + 1) % 5))).releaseActor = _
    rw [divNext, modNext]
    exact (repeatsFrame merge (q + 1)).owner

/-- All input in the recurring release suffix comes from actual queue and
matching end commands. Other handlers, sender responses, and runtime input
are not invented by this suffix. -/
theorem repeatedReleaseFitsScript (merge : OpaqueMerge.State) : FitsInputs (repeatedRun merge) releaseScript := by
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_,
    ?_, ?_, ?_, ?_,
    ?_, ?_, ?_, ?_, ?_, ?_,
    ?_, ?_, ?_, rfl⟩
  · intro n entry seen
    change nativeInputAt (roundEvent (n / 5) (n % 5)) = some entry at seen
    rw [releaseScriptAt]
    rcases relevantPhase n with h | h | h | h | h <;>
      rw [h] at seen ⊢ <;> first | exact seen | cases seen
  · intro n entry intake arrives
    change nativeInputAt (roundEvent (n / 5) (n % 5)) = some entry
    rw [releaseScriptAt] at arrives
    rcases relevantPhase n with h | h | h | h | h <;> rw [h] at arrives ⊢
    · cases arrives
    · exact arrives
    · have what : entry = .releaseEnd (2 + n / 5) := (Option.some.inj arrives).symm
      subst entry
      exact intake.elim
    · cases arrives
    · cases arrives
  · intro n id
    rw [releaseScriptAt]
    change roundInput (n / 5) (n % 5) = some (.ready id) ↔ roundEvent (n / 5) (n % 5) = .ingress (.ready id)
    rcases relevantPhase n with h | h | h | h | h <;> rw [h] <;>
      exact ⟨(by intro bad; cases bad), (by intro bad; cases bad)⟩
  · intro n stop
    rw [releaseScriptAt]
    change roundInput (n / 5) (n % 5) = some (.stopFeed stop) ↔
      roundEvent (n / 5) (n % 5) = .ingress (.stopFeed stop)
    rcases relevantPhase n with h | h | h | h | h <;> rw [h] <;>
      exact ⟨(by intro bad; cases bad), (by intro bad; cases bad)⟩
  · intro n id impossible
    change timedEvent (roundEvent (n / 5) (n % 5)) = some (.connected id) at impossible
    rcases relevantPhase n with h | h | h | h | h <;> rw [h] at impossible <;> cases impossible
  · intro n ask impossible
    change timedEvent (roundEvent (n / 5) (n % 5)) = some (.base (.engine (.engine (.answerAsk ask)))) at impossible
    rcases relevantPhase n with h | h | h | h | h <;> rw [h] at impossible <;> cases impossible
  · intro n episode seen
    exact .inr (beginHasQueue merge n episode seen)
  · intro n episode
    rw [releaseScriptAt]
    change roundInput (n / 5) (n % 5) = some (.releaseEnd episode) ↔
      roundEvent (n / 5) (n % 5) = .releaseEndInput episode
    rcases relevantPhase n with h | h | h | h | h <;> simp [h, roundInput, roundEvent]
  · intro n id impossible
    change roundEvent (n / 5) (n % 5) = .request (.lose id) at impossible
    rcases relevantPhase n with h | h | h | h | h <;> rw [h] at impossible <;> cases impossible
  · intro n impossible
    change roundEvent (n / 5) (n % 5) = .gap .disconnect at impossible
    rcases relevantPhase n with h | h | h | h | h <;> rw [h] at impossible <;> cases impossible
  · intro _ _ _ impossible; cases impossible
  · intro _ _ impossible; cases impossible
  · intro _ _ impossible; cases impossible
  · intro _ _ impossible; cases impossible
  · intro _ _ impossible; cases impossible
  · intro _ _ impossible; cases impossible
  · intro index command listed _
    change roundInput (index / 5) (index % 5) = some command at listed
    exact ⟨index, by simp [releaseScript, listed]⟩
  · intro n index arrived missing
    change (roundInput (n / 5) (n % 5)).map (fun _ => n) = some index at arrived
    cases known : roundInput (n / 5) (n % 5) with
    | none => rw [known] at arrived; cases arrived
    | some input =>
      rw [known] at arrived
      have same : n = index := Option.some.inj arrived
      subst index
      change roundInput (n / 5) (n % 5) = none at missing
      rw [known] at missing
      cases missing
  · intro n m i j before first second
    have sample {n i : Nat} (arrived : releaseScript.arrival n = some i) : n = i := by
      change (roundInput (n / 5) (n % 5)).map (fun _ => n) = some i at arrived
      cases known : roundInput (n / 5) (n % 5) <;> rw [known] at arrived
      · cases arrived
      · exact Option.some.inj arrived
    rw [← sample first, ← sample second]
    exact before

theorem repeatedReleaseCausalScript (merge : OpaqueMerge.State) :
    CausalInputs (repeatedRun merge) releaseScript := by
  have fitted := repeatedReleaseFitsScript merge
  refine ⟨fitted, ?_, ?_, ?_⟩
  · intro n id impossible
    change roundEvent (n / 5) (n % 5) = .ingress (.ready id) at impossible
    rcases relevantPhase n with h | h | h | h | h <;> rw [h] at impossible <;> cases impossible
  · intro n stop impossible
    change roundEvent (n / 5) (n % 5) = .ingress (.stopFeed stop) at impossible
    rcases relevantPhase n with h | h | h | h | h <;> rw [h] at impossible <;> cases impossible
  · intro n req impossible
    rw [releaseScriptAt] at impossible
    rcases relevantPhase n with h | h | h | h | h <;> rw [h] at impossible <;> cases impossible

#print axioms repeatedReleaseCausalScript
#print axioms repeatedReleaseFitsScript

private theorem shareFleetEdge {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p (.fleet e) t)
    (timing : ∀ f, Original.permitsNativeFleet s e f → skipsDrain.permitsNativeFleet s e f) :
    RuleRunner.Step skipsDrain s p (.fleet e) t := by
  cases move with
  | fleet edge mode gap permit parent native drain =>
    exact .fleet _ (.native (Audit.originalStep edge)) mode gap permit parent (timing _ native) drain
  | admission edge mode gap permit parent native drain =>
    exact .admission _ edge mode gap permit parent (timing _ native) drain
  | parent edge mode gap permit native drain =>
    exact .parent _ edge mode gap permit (timing _ native) drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem shareGrantPrefix (merge : OpaqueMerge.State) (n : Nat) (early : n < 5) :
    RuleRunner.Step skipsDrain (grantLaunchState merge n) (grantLaunchOwner n) (grantLaunchEvent n)
      (grantLaunchState merge (n + 1)) := by
  have edge := grantLaunchStep merge n (by omega)
  rcases n with _ | _ | _ | _ | _ | n
  · exact shareFleetEdge edge (fun _ h => h)
  · cases edge
    exact .eligibility _ _ (by assumption) (.native (Audit.originalStep (by assumption)))
      (by assumption) (by assumption) (by assumption) (by assumption)
  · exact shareFleetEdge edge (fun _ h => h)
  · exact shareFleetEdge edge (fun _ h => h)
  · exact shareFleetEdge edge (fun _ h => ⟨h.1, rfl, h.2.2⟩)
  · omega

private def releasePrefixState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 5 then grantLaunchState merge n else
    match n with
    | 6 | 7 | 8 => starting merge
    | 9 => paused merge
    | 10 => queued merge
    | 11 => finishing merge
    | 12 => reopened merge
    | _ => repaused merge

private def releasePrefixEvent (n : Nat) : RuleRunner.Event :=
  if n < 5 then grantLaunchEvent n else
    match n with
    | 5 => .sender (.offer (.grant 3))
    | 6 => .sender (.arrive (.grant 3))
    | 7 => .sender (.receive (.grant 3))
    | 8 => .fleet (.beginRelease 1)
    | 9 => .queueRelease 2 actor
    | 10 => .releaseEndInput 1
    | 11 => .fleet (.finishRelease 1)
    | _ => .fleet (.beginRelease 2)

private def releasePrefixOwner (n : Nat) : Part :=
  if n < 5 then grantLaunchOwner n else if n = 5 then .dispatch else .daemon

private def releasePrefixSenderEvent : Nat → Option SenderAction
  | 5 => some (.offer (.grant 3))
  | 6 => some (.arrive (.grant 3))
  | 7 => some (.receive (.grant 3))
  | _ => none

private def releasePrefixSender (n : Nat) : SenderState :=
  if n ≤ 5 then {} else if n = 6 then GrantMailbox.offered 3 else
    if n = 7 then GrantMailbox.arrived 3 else settledGrantMail

private theorem localEdge {rules : Rules} {s t : RuleRunner.State} {p e mail}
    (step : RuleRunner.Step rules s p e t) (quiet : s.native.pendingInput = none) :
    ComposedStep rules s mail p e none t mail :=
  CloseMail.normalLocalStep step (by simp [Rules.allowsNormal, quiet])

private theorem sharedReleasePrefix (merge : OpaqueMerge.State) (n : Nat) (early : n < 12) :
    ∀ rules, (rules = Original ∨ rules = skipsDrain) →
      ComposedStep rules (releasePrefixState merge n) (releasePrefixSender n) (releasePrefixOwner n)
        (releasePrefixEvent n) (releasePrefixSenderEvent n) (releasePrefixState merge (n + 1))
        (releasePrefixSender (n + 1)) := by
  intro rules allowed
  by_cases boot : n < 5
  · have here : n ≤ 5 := by omega
    have next : n + 1 ≤ 5 := by omega
    have noSender : releasePrefixSenderEvent n = none := by
      rcases n with _ | _ | _ | _ | _ | n <;> first | rfl | omega
    have quiet : (grantLaunchState merge n).native.pendingInput = none := by
      rcases n with _ | _ | _ | _ | _ | n <;> first | rfl | omega
    simp only [releasePrefixState, here, next, ite_true, releasePrefixSender, releasePrefixEvent, boot,
      releasePrefixOwner, noSender]
    rcases allowed with rfl | rfl
    · exact localEdge (grantLaunchStep merge n (by omega)) quiet
    · exact localEdge (shareGrantPrefix merge n boot) quiet
  have phases : n = 5 ∨ n = 6 ∨ n = 7 ∨ n = 8 ∨ n = 9 ∨ n = 10 ∨ n = 11 := by omega
  rcases phases with rfl | rfl | rfl | rfl | rfl | rfl | rfl
  · exact (GrantMailbox.settleConfiguredGrant merge rules).1
  · exact (GrantMailbox.settleConfiguredGrant merge rules).2.1
  · exact (GrantMailbox.settleConfiguredGrant merge rules).2.2
  · rcases allowed with rfl | rfl
    · exact localEdge (beginFirst merge) rfl
    · exact localEdge (shareFleetEdge (beginFirst merge)
        (fun _ _ => ⟨trivial, Or.inl ⟨rfl, Or.inr (Or.inr (Or.inl rfl))⟩⟩)) rfl
  · exact localEdge (.queueRelease _ 1 2 actor rfl (by decide) rfl) rfl
  · exact localEdge (.releaseEndInput _ 1) rfl
  · rcases allowed with rfl | rfl
    · exact localEdge (finishFirst merge) rfl
    · exact localEdge (shareFleetEdge (finishFirst merge) (fun _ h => h)) rfl

/-- Both policies take the same configured boot, durable mailbox delivery,
queued release input and matching completion. The mutant's very next edge
reaches the already-indexed infinite suffix. -/
theorem repeatedReleaseSharesBootPrefix (merge : OpaqueMerge.State) :
    (∀ n < 12, ∀ rules, (rules = Original ∨ rules = skipsDrain) →
      ComposedStep rules (releasePrefixState merge n) (releasePrefixSender n) (releasePrefixOwner n)
        (releasePrefixEvent n) (releasePrefixSenderEvent n) (releasePrefixState merge (n + 1))
        (releasePrefixSender (n + 1))) ∧
      ComposedStep skipsDrain (releasePrefixState merge 12) (releasePrefixSender 12)
        (releasePrefixOwner 12) (releasePrefixEvent 12) none ((repeatedRun merge).state 0)
        ((repeatedRun merge).sender 0) ∧
      ComposedStep Original (releasePrefixState merge 12) (releasePrefixSender 12) .daemon
        (.fleet (.send 3)) none (sent merge) settledGrantMail :=
  ⟨sharedReleasePrefix merge, localEdge (beginSecond merge) rfl, localEdge (sendOriginal merge) rfl⟩

#print axioms repeatedReleaseSharesBootPrefix

private def spliceRelease {α : Type} (before after : Nat → α) (n : Nat) : α :=
  if n < 13 then before n else after (n - 13)

/-- The mutant executes the same selected rule set from configured boot
through every recurring pause. There is no policy switch at the splice. -/
def repeatedReleaseFromBoot (merge : OpaqueMerge.State) : Runner skipsDrain where
  state := spliceRelease (releasePrefixState merge) (repeatedRun merge).state
  sender := spliceRelease releasePrefixSender (repeatedRun merge).sender
  owner := spliceRelease releasePrefixOwner (repeatedRun merge).owner
  event := spliceRelease releasePrefixEvent (repeatedRun merge).event
  senderEvent := spliceRelease releasePrefixSenderEvent (repeatedRun merge).senderEvent
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    by_cases before : n < 12
    · have here : n < 13 := by omega
      have next : n + 1 < 13 := by omega
      simpa only [spliceRelease, here, next, ite_true] using
        sharedReleasePrefix merge n before skipsDrain (Or.inr rfl)
    · by_cases cut : n = 12
      · subst n
        exact (repeatedReleaseSharesBootPrefix merge).2.1
      · have here : ¬ n < 13 := by omega
        have next : ¬ n + 1 < 13 := by omega
        have advance : n + 1 - 13 = n - 13 + 1 := by omega
        have uniform : (repeatedRun merge).originalUntil = 0 := rfl
        simpa only [spliceRelease, here, next, ite_false, Nat.not_lt_zero, advance, uniform] using
          (repeatedRun merge).valid (n - 13)

theorem repeatedReleaseBoots (merge : OpaqueMerge.State) : Boots (repeatedReleaseFromBoot merge) := by
  exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩,
    (by intro _ impossible; cases impossible), (by intro _ impossible; cases impossible), rfl, rfl⟩

theorem repeatedReleaseFromBootClock (merge : OpaqueMerge.State) : ClockRuns (repeatedReleaseFromBoot merge) := by
  intro n deadline
  let q := max n deadline
  refine ⟨13 + 5 * q, by dsimp [q]; have := Nat.le_max_left n deadline; omega, ?_⟩
  have cut : ¬ 13 + 5 * q < 13 := by omega
  have elapsed : 13 + 5 * q - 13 = 5 * q := by omega
  have div : 5 * q / 5 = q := by omega
  have modEq : 5 * q % 5 = 0 := by omega
  change deadline ≤ (timed (spliceRelease _ (repeatedRun merge).state (13 + 5 * q))).now
  rw [spliceRelease, ite_eq_right cut, elapsed]
  change deadline ≤ (timed (roundState merge (5 * q / 5) (5 * q % 5))).now
  rw [div, modEq]
  change deadline ≤ (timed (repeats merge q)).now
  rw [repeatedTime]
  have := Nat.le_max_right n deadline
  dsimp [q]
  omega

private theorem suffixAtBoot (merge : OpaqueMerge.State) (n : Nat) :
    (repeatedReleaseFromBoot merge).state (13 + n) = (repeatedRun merge).state n ∧
    (repeatedReleaseFromBoot merge).event (13 + n) = (repeatedRun merge).event n := by
  have later : ¬ 13 + n < 13 := by omega
  simp [repeatedReleaseFromBoot, spliceRelease, later]

theorem repeatedReleaseFromBootOperator (merge : OpaqueMerge.State) :
    ReleaseOperatorService (repeatedReleaseFromBoot merge) := by
  intro n episode active unended
  by_cases prefixSample : n < 13
  · have during : n = 9 ∨ n = 10 := by
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
      all_goals first
      | exact Or.inl rfl
      | exact Or.inr rfl
      | omega
      | (cases active <;> cases unended)
    rcases during with rfl | rfl
    · have fixed : episode = 1 := (Fleet.Release.active.inj active).symm
      subst episode
      exact ⟨10, by decide, rfl, rfl⟩
    · have fixed : episode = 1 := (Fleet.Release.active.inj active).symm
      subst episode
      exact ⟨10, Nat.le_refl _, rfl, rfl⟩
  · let k := n - 13
    have atCut : n = 13 + k := by dsimp [k]; omega
    have observed := (suffixAtBoot merge k).1
    rw [atCut, observed] at active unended
    obtain ⟨m, later, stillActive, rawEnd⟩ := repeatedOperator merge k episode active unended
    have frames := suffixAtBoot merge m
    exact ⟨13 + m, by omega, by rw [frames.1]; exact stillActive, frames.2.trans rawEnd⟩

theorem repeatedReleaseFromBootKeepsExactTicket (merge : OpaqueMerge.State) (inputs : InputTrace) :
    ∀ n ≥ 13, ¬ StartSent (repeatedReleaseFromBoot merge) n 3 key ∧
      ¬ StartNoLongerOwed (repeatedReleaseFromBoot merge) (project (repeatedReleaseFromBoot merge) inputs) n 3 key := by
  let r := repeatedReleaseFromBoot merge
  have onlyOrigin (epoch n : Nat) (candidate : StartClock) (row : Issue)
      (written : StartWritten r n 3 candidate)
      (found : (world (r.state n)).dispatch.issues candidate.key.issue = some row)
      (stamp : row.modeEpoch = epoch) : epoch = 0 := by
    by_cases before : n < 13
    · have origin : n = 4 := by
        rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
        all_goals first
        | rfl
        | omega
        | (exfalso; have missing := written.2.1
           change (none : Option StartClock) = some candidate at missing
           cases missing)
        | (exfalso; have allocated := written.1
           change some ticket = none at allocated
           cases allocated)
      subst n
      have next := written.2.1
      change some ticket = some candidate at next
      have same := Option.some.inj next
      subst candidate
      change some issue = some row at found
      have fixed := Option.some.inj found
      subst row
      exact stamp.symm
    · let k := n - 13
      have atCut : n = 13 + k := by dsimp [k]; omega
      have missing := written.1
      rw [atCut, (suffixAtBoot merge k).1, (repeatedPending merge k).1] at missing
      cases missing
  have mode : (project r inputs).attemptMode 3 = 0 := by
    classical
    let observed := fun epoch => ∃ n candidate x, StartWritten r n 3 candidate ∧
      (world (r.state n)).dispatch.issues candidate.key.issue = some x ∧ x.modeEpoch = epoch
    change (if h : ∃ epoch, observed epoch then some (Classical.choose h) else none).getD 0 = 0
    split
    · rename_i origin
      obtain ⟨n, candidate, row, written, found, stamp⟩ := Classical.choose_spec origin
      exact onlyOrigin _ n candidate row written found stamp
    · rfl
  intro n later
  let k := n - 13
  have atCut : n = 13 + k := by dsimp [k]; omega
  rw [atCut]
  have frames := suffixAtBoot merge k
  have known : (world (r.state (13 + k))).dispatch.issues 0 = some issue := by
    change (world ((repeatedReleaseFromBoot merge).state (13 + k))).dispatch.issues 0 = _
    rw [frames.1]
    exact repeatedIssue merge k
  constructor
  · intro sent
    have seen := sent.1
    change timedEvent ((repeatedReleaseFromBoot merge).event (13 + k)) = some (.send 3) at seen
    rw [frames.2] at seen
    exact (neverChoseSendOrCancel merge k).1 seen
  · rintro (notCurrent | ⟨row, found, different⟩ | ⟨i, cancelled⟩)
    · exact notCurrent ⟨issue, known, rfl, Or.inl rfl⟩
    · have same := Option.some.inj (known.symm.trans found)
      subst row
      exact different mode.symm
    · change (repeatedReleaseFromBoot merge).event (13 + k) = .drain (.cancelStart i 3) at cancelled
      rw [frames.2] at cancelled
      exact (neverChoseSendOrCancel merge k).2 i cancelled

private theorem repeatedReleaseFinishes (merge : OpaqueMerge.State) (k : Nat) :
    ∃ m ≥ k, ∃ episode, Seen (repeatedReleaseFromBoot merge) m (.finishRelease episode) := by
  refine ⟨13 + (5 * k + 3), by omega, 2 + k, ?_⟩
  change timedEvent ((repeatedReleaseFromBoot merge).event (13 + (5 * k + 3))) = _
  rw [(suffixAtBoot merge (5 * k + 3)).2]
  have div : (5 * k + 3) / 5 = k := by omega
  have rem : (5 * k + 3) % 5 = 3 := by omega
  change timedEvent (roundEvent ((5 * k + 3) / 5) ((5 * k + 3) % 5)) = _
  rw [div, rem] <;> rfl

private theorem captureKeepsDrainControl (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) :
    (capture s e t).native.drain.control = s.native.drain.control := by
  unfold capture NativeState.captureFleet
  split <;> rfl

private theorem releaseEndKeepsDrainControl (s : RuleRunner.State) (ep : Nat) :
    (ended s ep).native.drain.control = s.native.drain.control := by
  by_cases active : s.fleet.fleet.release = .active ep <;>
    simp [ended, queueNext, NativeState.recordReleaseEnd, active]

private theorem completedEpisodeKeepsDrainControl (s : RuleRunner.State) (ep : Nat) :
    (gapAfter s ep).native.drain.control = s.native.drain.control := by
  unfold gapAfter
  exact (captureKeepsDrainControl _ _ _).trans (releaseEndKeepsDrainControl s ep)

private theorem recurringDrainControl (merge : OpaqueMerge.State) (n : Nat) :
    ((repeatedRun merge).state n).native.drain.control = (fun _ => none) := by
  have stable (round : Nat) : (repeats merge round).native.drain.control = (fun _ => none) := by
    induction round with
    | zero => rfl
    | succ q ih =>
      let s := repeats merge q
      change (nextPause (elapsed s) (2 + q)).native.drain.control = _
      unfold nextPause
      exact (captureKeepsDrainControl _ _ _).trans
        ((completedEpisodeKeepsDrainControl _ _).trans ((captureKeepsDrainControl _ _ _).trans ih))
  let q := n / 5
  let j := n % 5
  have which : j = 0 ∨ j = 1 ∨ j = 2 ∨ j = 3 ∨ j = 4 := by dsimp [j]; omega
  let s := repeats merge q
  change (roundState merge q j).native.drain.control = _
  have timed : (elapsed s).native.drain.control = (fun _ => none) :=
    (captureKeepsDrainControl _ _ _).trans (stable q)
  rcases which with h | h | h | h | h <;> rw [h]
  · exact stable q
  · exact timed
  · exact timed
  · exact (releaseEndKeepsDrainControl _ _).trans timed
  · exact (completedEpisodeKeepsDrainControl _ _).trans timed

private theorem repeatedSendAvailability (merge : OpaqueMerge.State) (inputs : InputTrace) :
    let r := repeatedReleaseFromBoot merge
    JointLaunchAvailability r (project r inputs) (.send 3 ticket) := by
  dsimp only
  intro first recurrence k later
  have after : first ≤ max k 13 := Nat.le_trans later (Nat.le_max_left ..)
  obtain ⟨m, future, runnable⟩ := recurrence (max k 13) after
  have past : 13 ≤ m := Nat.le_trans (Nat.le_max_right k 13) future
  have splice : (repeatedReleaseFromBoot merge).state m = (repeatedRun merge).state (m - 13) := by
    change spliceRelease (releasePrefixState merge) (repeatedRun merge).state m = _
    simp [spliceRelease, Nat.not_lt_of_ge past]
  refine ⟨m, Nat.le_trans (Nat.le_max_left ..) future, runnable, ?_, ?_⟩
  · intro cursor atCursor
    rw [splice] at atCursor
    have missing : ((repeatedRun merge).state (m - 13)).gap = none :=
      congrArg (fun v => v.2.1) (roundTransport merge (m - 13))
    rw [missing] at atCursor
    cases atCursor
  · rw [splice]
    let s := (repeatedRun merge).state (m - 13)
    have missing : s.native.drain.control key.issue = none :=
      congrArg (fun map => map key.issue) (recurringDrainControl merge (m - 13))
    change (s.native.drain.ledger s.fleet key.issue).process ≠ .crashed
    unfold NativeDrain.State.ledger
    rw [missing]
    cases (NativeDrain.world s.fleet).dispatch.issues key.issue <;> (intro impossible; cases impossible)

/-- In a booted execution, episode two completes and the queued third pause
reopens no opportunity to send or obsolete the original carried ticket. -/
theorem repeatedReleaseFromBootRefutesProgress (merge : OpaqueMerge.State) (inputs : InputTrace) :
    ¬ ReleaseProgress (repeatedReleaseFromBoot merge) (project (repeatedReleaseFromBoot merge) inputs) := by
  have kept := repeatedReleaseFromBootKeepsExactTicket merge inputs
  exact undrainedTicketBreaksReleaseProgress (n := 16) (episode := 2) (id := 3) (ticket := ticket)
    rfl rfl ⟨rfl, rfl, rfl, rfl⟩ (kept 17 (by decide)).2 (repeatedSendAvailability merge inputs)
    ⟨18, by decide, (by intro impossible; cases impossible),
      fun m after before => by
        have sample : m = 17 := by omega
        subst m
        exact ⟨(kept 17 (by decide)).1, (kept 18 (by decide)).2, (by intro impossible; cases impossible)⟩⟩

theorem repeatedReleaseFromBootHasExactTrigger (merge : OpaqueMerge.State) (inputs : InputTrace) :
    let r := repeatedReleaseFromBoot merge
    Seen r 16 (.finishRelease 2) ∧ PendingStart (r.state 17) 3 ticket ∧
    ¬ StartNoLongerOwed r (project r inputs) 17 3 ticket.key ∧
    ∀ k ≥ 16, ∃ m ≥ k, ∃ episode, Seen r m (.finishRelease episode) :=
  ⟨rfl, ⟨rfl, rfl, rfl, rfl⟩, (repeatedReleaseFromBootKeepsExactTicket merge inputs 17 (by decide)).2,
    fun k _ => repeatedReleaseFinishes merge k⟩

private def undrainedPolicy (bad : Bool) : Rules := if bad then skipsDrain else Original
private def secondStopRequest (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  StopCleanup.submitted (secondLive merge bad)
private noncomputable def secondStopped (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  StopCleanup.stopped (secondStopRequest merge bad) issue
private noncomputable def secondRetired (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  CloseCleanup.retired (secondStopped merge bad)
private noncomputable def secondClean (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  CloseCleanup.released (secondRetired merge bad)
private def stopReceiptPayload : ReplyPayload := .terminal .committed
private def secondMail : SenderState := CloseMail.received settledGrantMail (.terminal 8) stopReceiptPayload
private def stopOffered : SenderState := CloseMail.offered settledGrantMail (.terminal 8)
private def stopArrived : SenderState := CloseMail.arrived settledGrantMail (.terminal 8)

private theorem secondStopSubmit (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (undrainedPolicy bad) (secondLive merge bad) .agent (.fleet StopCleanup.submit)
      (secondStopRequest merge bad) := by
  apply StopCleanup.submitStop (x := issue)
  · cases bad <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  · cases bad <;> exact ⟨issue, rfl, rfl, rfl, rfl, by intro _ impossible; cases impossible⟩
  · cases bad <;> rfl
  · rfl
  · cases bad <;> rfl
  · cases bad <;> exact ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
  · cases bad <;> rfl

private theorem secondStopAnswer (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (undrainedPolicy bad) (secondStopRequest merge bad) .dispatch (.fleet StopCleanup.answer)
      (secondStopped merge bad) := by
  apply StopCleanup.commitStop
  · cases bad <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  · cases bad <;> rfl
  · rfl
  · exact .inl rfl
  · rfl
  · rfl
  · cases bad <;> rfl
  · cases bad <;> rfl
  · cases bad <;> rfl
  · cases bad <;> exact ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
  · cases bad <;> rfl
  · cases bad <;> rfl

private theorem secondRetireRelease (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (undrainedPolicy bad) (secondStopped merge bad) .daemon (.retireOlder 3) (secondRetired merge bad) ∧
    RuleRunner.Step (undrainedPolicy bad) (secondRetired merge bad) .daemon (.fleet CloseCleanup.releaseEvent)
      (secondClean merge bad) := by
  cases bad <;> exact CloseCleanup.retireAndRelease (row := issue.withStop key (.person 0)) rfl rfl rfl rfl rfl rfl
    (Nat.zero_lt_succ 0) rfl rfl rfl

private theorem secondStopExchange (merge : OpaqueMerge.State) (bad : Bool) :
    let s := secondClean merge bad
    let r := undrainedPolicy bad
    ComposedStep r s settledGrantMail .dispatch (.sender (.offer (.terminal 8))) (some (.offer (.terminal 8))) s stopOffered ∧
    ComposedStep r s stopOffered .agent (.sender (.arrive (.terminal 8))) (some (.arrive (.terminal 8))) s stopArrived ∧
    ComposedStep r s stopArrived .agent (.sender (.receive (.terminal 8))) (some (.receive (.terminal 8))) s secondMail := by
  refine CloseMail.exchange (by intro _ impossible; cases impossible) ?_ ?_ ⟨rfl, rfl, rfl⟩ ?_
  · cases bad <;> intro impossible <;> cases impossible
  · cases bad <;> rfl
  · cases bad <;> rfl

/-- After the common ready frame both policies consume the same authenticated
stop, reconcile the earlier epoch, and settle the retained stop mailbox. -/
theorem configuredUndrainedStopSettlement (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Path (undrainedPolicy bad) (secondLive merge bad) (secondClean merge bad) ∧
      (fleet (secondClean merge bad)).occupied = [] ∧
      (fleet (secondClean merge bad)).finalReplies 8 = some .committed ∧
      secondMail.reply (.terminal 8) = some stopReceiptPayload := by
  have cleanup := secondRetireRelease merge bad
  refine ⟨.next (.next (.next (.next .initial (secondStopSubmit merge bad)) (secondStopAnswer merge bad))
    cleanup.1) cleanup.2, rfl, ?_, rfl⟩
  cases bad <;> rfl

private def finitePaused (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  if bad then repaused merge else drainedPause merge
private def finiteSent (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  if bad then sendTicket (completeSecond (finitePaused merge bad)) else completeSecond (finitePaused merge bad)

private noncomputable def finiteReleaseState (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : RuleRunner.State :=
  if n ≤ 12 then releasePrefixState merge n else
  match n with
  | 13 => if bad then repaused merge else sent merge
  | 14 => finitePaused merge bad
  | 15 => recordSecondEnd (finitePaused merge bad)
  | 16 => completeSecond (finitePaused merge bad)
  | 17 => finiteSent merge bad
  | 18 => bufferReady (finiteSent merge bad)
  | 19 => secondLive merge bad
  | 20 => secondStopRequest merge bad
  | 21 => secondStopped merge bad
  | 22 => secondRetired merge bad
  | _ => secondClean merge bad

private def finiteReleaseSender (n : Nat) : SenderState :=
  if n ≤ 23 then releasePrefixSender n else
  match n with
  | 24 => stopOffered
  | 25 => stopArrived
  | _ => secondMail

private def finiteReleaseSenderEvent (n : Nat) : Option SenderAction :=
  match n with
  | 23 => some (.offer (.terminal 8))
  | 24 => some (.arrive (.terminal 8))
  | 25 => some (.receive (.terminal 8))
  | _ => releasePrefixSenderEvent n

private def finiteReleaseEvent (bad : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 12 then releasePrefixEvent n else
  match n with
  | 12 => if bad then .fleet (.beginRelease 2) else .fleet (.send 3)
  | 13 => if bad then .fleet releaseSample else .fleet (.beginRelease 2)
  | 14 => .releaseEndInput 2
  | 15 => .fleet (.finishRelease 2)
  | 16 => if bad then .fleet (.send 3) else .fleet releaseSample
  | 17 => .ingress (.ready 3)
  | 18 => .acceptReady 3
  | 19 => .fleet StopCleanup.submit
  | 20 => .fleet StopCleanup.answer
  | 21 => .retireOlder 3
  | 22 => .fleet CloseCleanup.releaseEvent
  | 23 => .sender (.offer (.terminal 8))
  | 24 => .sender (.arrive (.terminal 8))
  | _ => .sender (.receive (.terminal 8))

private def finiteReleaseOwner (n : Nat) : Part :=
  if n < 12 then releasePrefixOwner n else
  match n with
  | 19 | 24 | 25 => .agent
  | 20 | 23 => .dispatch
  | _ => .daemon

private theorem finiteReleaseStep (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (before : n < 26) :
    ComposedStep (undrainedPolicy bad) (finiteReleaseState merge bad n) (finiteReleaseSender n) (finiteReleaseOwner n)
      (finiteReleaseEvent bad n) (finiteReleaseSenderEvent n) (finiteReleaseState merge bad (n + 1))
      (finiteReleaseSender (n + 1)) := by
  by_cases shared : n < 12
  · have here : n ≤ 12 := by omega
    have after : n + 1 ≤ 12 := by omega
    have mail : n ≤ 23 := by omega
    have nextMail : n + 1 ≤ 23 := by omega
    have sender : finiteReleaseSenderEvent n = releasePrefixSenderEvent n := by
      unfold finiteReleaseSenderEvent
      split <;> first | rfl | omega
    have rule : undrainedPolicy bad = Original ∨ undrainedPolicy bad = skipsDrain := by
      cases bad
      · exact .inl rfl
      · exact .inr rfl
    simpa only [finiteReleaseState, finiteReleaseSender, finiteReleaseOwner, finiteReleaseEvent,
      here, after, mail, nextMail, sender, shared, ite_true] using
      sharedReleasePrefix merge n shared (undrainedPolicy bad) rule
  have phases : n = 12 ∨ n = 13 ∨ n = 14 ∨ n = 15 ∨ n = 16 ∨ n = 17 ∨ n = 18 ∨
      n = 19 ∨ n = 20 ∨ n = 21 ∨ n = 22 ∨ n = 23 ∨ n = 24 ∨ n = 25 := by omega
  rcases phases with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl
  · cases bad
    · exact localEdge (sendOriginal merge) rfl
    · exact localEdge (beginSecond merge) rfl
  · cases bad
    · exact localEdge (queuedPauseAfterSend merge) rfl
    · exact localEdge (releaseSampleStep rfl rfl rfl rfl) rfl
  · cases bad
    · exact localEdge (configuredSecondEndIsShared merge).1.1 rfl
    · exact localEdge (configuredSecondEndIsShared merge).2.1.1 rfl
  · cases bad
    · exact localEdge (configuredSecondEndIsShared merge).1.2 rfl
    · exact localEdge (configuredSecondEndIsShared merge).2.1.2 rfl
  · cases bad
    · exact localEdge (releaseSampleStep rfl rfl rfl rfl) rfl
    · exact localEdge (sendAfterSecond merge) rfl
  · cases bad <;> exact localEdge (acceptReadyAfterSecond merge _).1 rfl
  · cases bad <;>
      exact ⟨(acceptReadyAfterSecond merge _).2, rfl, .inr (.inr ⟨.ready 3, rfl,
        (show RuleRunner.NativeUrgency.handles (.ready 3) (.acceptReady 3) from Or.inl rfl)⟩)⟩
  · exact localEdge (secondStopSubmit merge bad) (by cases bad <;> rfl)
  · exact localEdge (secondStopAnswer merge bad) (by cases bad <;> rfl)
  · exact localEdge (secondRetireRelease merge bad).1 (by cases bad <;> rfl)
  · exact localEdge (secondRetireRelease merge bad).2 (by cases bad <;> rfl)
  · exact (secondStopExchange merge bad).1
  · exact (secondStopExchange merge bad).2.1
  · exact (secondStopExchange merge bad).2.2

/-- The same operator and runtime commands are taken at the same samples.
The padding steps are legal zero-time fleet observations, not synthetic edges. -/
noncomputable def undrainedPrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (undrainedPolicy bad) 26 where
  state := finiteReleaseState merge bad
  sender := finiteReleaseSender
  owner := finiteReleaseOwner
  event := finiteReleaseEvent bad
  senderEvent := finiteReleaseSenderEvent
  valid := finiteReleaseStep merge bad

private theorem secondOnlyIssue (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId) :
    (world (secondClean merge bad)).dispatch.issues i =
      if i = 0 then some (issue.withStop key (.person 0)) else none := by
  by_cases root : i = 0
  · subst i
    cases bad <;> rfl
  · rw [ite_eq_right root]
    have absent : (world (secondStopRequest merge bad)).dispatch.issues i = none := by
      cases bad <;>
        change put (put (fun _ : IssueId => none) 0 (some _)) 0 (some issue) i = none <;>
        simp only [put, ite_eq_right root]
    have frame : (world (secondClean merge bad)).dispatch.issues =
        ((world (secondStopRequest merge bad)).stopFamily key issue (.person 0)).dispatch.issues := by
      cases bad <;> rfl
    rw [frame]
    simp [World.stopFamily, key, put, root, absent]

private theorem secondNoCandidate (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId)
    (x : Issue) (route : Admission.Route) :
    ¬ (fleet (secondClean merge bad)).admission.candidate i x route := by
  rintro ⟨⟨found, _, _⟩, launch, _⟩
  change (world (secondClean merge bad)).dispatch.issues i = some x at found
  rw [secondOnlyIssue] at found
  by_cases root : i = 0
  · subst i
    have fixed : issue.withStop key (.person 0) = x := Option.some.inj found
    subst x
    cases route with
    | needsGrant => cases launch
    | alreadyWorking => rcases launch with h | h | h | h <;> cases h
  · rw [ite_eq_right root] at found
    cases found

private theorem secondReplies (merge : OpaqueMerge.State) (bad : Bool) (id : Nat) :
    (fleet (secondClean merge bad)).grants id = put (fun _ : Nat => none) 3 (some CloseCleanup.reservation) id ∧
    (fleet (secondClean merge bad)).grantReplies id = put (fun _ : Nat => none) 3 (some (.committed ⟨0, 2⟩)) id ∧
    (fleet (secondClean merge bad)).finalRequests id = put (fun _ : Nat => none) 8 (some StopCleanup.request) id ∧
    (fleet (secondClean merge bad)).finalReplies id = put (fun _ : Nat => none) 8 (some .committed) id := by
  cases bad <;> exact ⟨rfl, rfl, rfl, rfl⟩

private theorem secondMailSettled (merge : OpaqueMerge.State) (bad : Bool) (req : RequestRef)
    (durable : DurableReply (secondClean merge bad) req ≠ none) : secondMail.reply req ≠ none := by
  cases req with
  | work id => cases bad <;> exact (durable rfl).elim
  | parent k => cases bad <;> exact (durable rfl).elim
  | grant id =>
    by_cases same : id = 3
    · subst id; intro impossible; cases impossible
    · change ((fleet (secondClean merge bad)).grantReplies id).map ReplyPayload.grant ≠ none at durable
      rw [(secondReplies merge bad id).2.1] at durable
      exact (durable (by simp [put, same])).elim
  | terminal id =>
    by_cases same : id = 8
    · subst id; intro impossible; cases impossible
    · change ((fleet (secondClean merge bad)).finalReplies id).map ReplyPayload.terminal ≠ none at durable
      rw [(secondReplies merge bad id).2.2.2] at durable
      exact (durable (by simp [put, same])).elim

private theorem secondSettled (merge : OpaqueMerge.State) (bad : Bool) :
    SettledTail.Settled (secondClean merge bad) secondMail := by
  refine {
    unattached := ?_, ungapped := ?_, untracked := ?_, unbuffered := ?_, unqueued := ?_
    noReleaseActor := ?_, ready := ⟨2, ?_⟩, attemptsEnded := ?_
    noCandidates := secondNoCandidate merge bad
    noSlots := ?_, noEligibleAge := ?_, noRetry := (by intro; cases bad <;> exact .inl rfl), noPersonWait := ?_
    noAskIntent := ?_, noReport := ?_, noWorkChoice := ?_, noWorkRequests := ?_
    noParentPending := ?_, noParentOwed := ?_, noParentChoice := ?_, noParentDecision := ?_
    noWorkerFailure := ?_, noWorkerDue := ?_, finalizationRecorded := ?_, finalizationPublished := ?_
    noSavedReady := (by intro; cases bad <;> rfl)
    drainControlEmpty := (by intro; cases bad <;> rfl)
    noWorkerCancellation := (by intro; cases bad <;> rfl)
    grantAnswered := ?_, terminalAnswered := ?_
    mailReceived := secondMailSettled merge bad, mailNotOffered := ?_, mailNotExpired := ?_ }
  all_goals try (cases bad <;> rfl)
  all_goals try (intro k; cases bad <;> rfl)
  all_goals try (intro k since; cases bad <;> rfl)
  · intro id a known
    by_cases same : id = 3
    · subst id
      cases bad <;>
        have eq : some { CloseCleanup.architect with phase := .ended } = some a := known <;>
        exact congrArg Attempt.phase (Option.some.inj eq).symm
    · cases bad <;>
        change put (put (put (fun _ : SessionId => none) 3 (some pending)) 3 (some CloseCleanup.architect))
          3 (some { CloseCleanup.architect with phase := .ended }) id = some a at known <;>
        simp [put, same] at known
  · intro _ _ h; cases bad <;> cases h
  · intro _ _ h; cases bad <;> cases h
  · intro id _ held _ missing
    rw [(secondReplies merge bad id).1] at held
    rw [(secondReplies merge bad id).2.1] at missing
    by_cases same : id = 3
    · subst id; cases missing
    · simp [put, same] at held
  · intro id _ held missing
    rw [(secondReplies merge bad id).2.2.1] at held
    rw [(secondReplies merge bad id).2.2.2] at missing
    by_cases same : id = 8
    · subst id; cases missing
    · simp [put, same] at held
  · apply CloseMail.receivedClearsOffers
    intro req
    change put (put (fun _ : RequestRef => none) (.grant 3) (some ())) (.grant 3) none req = none
    by_cases same : req = .grant 3 <;> simp [put, same]
  · apply CloseMail.receivedClearsExpirations
    intro req
    change put (fun _ : RequestRef => none) (.grant 3) none req = none
    by_cases same : req = .grant 3 <;> simp [put, same]

private noncomputable def finiteTail (merge : OpaqueMerge.State) (bad : Bool) : Runner (undrainedPolicy bad) := by
  cases bad
  · exact SettledTail.quietRun (secondSettled merge false) .original
  · exact SettledTail.quietRun (secondSettled merge true) .undrainedRelease

private theorem finiteTailInitial (merge : OpaqueMerge.State) (bad : Bool) :
    (finiteTail merge bad).originalUntil = 0 ∧ (finiteTail merge bad).state 0 = (undrainedPrefix merge bad).state 26 ∧
      (finiteTail merge bad).sender 0 = (undrainedPrefix merge bad).sender 26 := by
  cases bad <;> exact ⟨rfl, rfl, rfl⟩

noncomputable def undrainedRun (merge : OpaqueMerge.State) (bad : Bool) : Runner (undrainedPolicy bad) :=
  let init := finiteTailInitial merge bad
  (undrainedPrefix merge bad).join (finiteTail merge bad) init.1 init.2.1 init.2.2

private theorem finiteReleaseCarry (merge : OpaqueMerge.State) (bad : Bool) :
    (undrainedPrefix merge bad).ReleaseCarry := by
  intro n before ep active unended
  have finite : n = 9 ∨ n = 10 ∨ n = 11 ∨ n = 13 ∨ n = 14 ∨ n = 15 := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
      _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
    all_goals first | omega | (cases bad <;> cases active)
  rcases finite with rfl | rfl | rfl | rfl | rfl | rfl
  · have fixed : ep = 1 := (Fleet.Release.active.inj active).symm
    subst ep; exact .inl ⟨10, by decide, by decide, rfl, rfl⟩
  · have fixed : ep = 1 := (Fleet.Release.active.inj active).symm
    subst ep; exact .inl ⟨10, by decide, by decide, rfl, rfl⟩
  · have done : ((undrainedPrefix merge bad).state 11).native.releaseEnds ep = some () := by
      have fixed : ep = 1 := (Fleet.Release.active.inj active).symm
      subst ep; rfl
    rw [done] at unended
    cases unended
  · cases bad
    · cases active
    · have fixed : ep = 2 := (Fleet.Release.active.inj active).symm
      subst ep; exact .inl ⟨14, by decide, by decide, rfl, rfl⟩
  · have fixed : ep = 2 := by cases bad <;> exact (Fleet.Release.active.inj active).symm
    subst ep; cases bad <;> exact .inl ⟨14, by decide, by decide, rfl, rfl⟩
  · have fixed : ep = 2 := by cases bad <;> exact (Fleet.Release.active.inj active).symm
    subst ep
    cases bad <;> cases unended

theorem undrainedRunFair (merge : OpaqueMerge.State) (bad : Bool) : Temporal (undrainedRun merge bad) := by
  let init := finiteTailInitial merge bad
  have fair : Temporal (finiteTail merge bad) := by
    cases bad
    · exact SettledTail.quietRunTemporal (secondSettled merge false) .original
    · exact SettledTail.quietRunTemporal (secondSettled merge true) .undrainedRelease
  exact (undrainedPrefix merge bad).temporalJoin (finiteTail merge bad) init.1 init.2.1 init.2.2
    (finiteReleaseCarry merge bad) fair

private theorem finiteBefore (merge : OpaqueMerge.State) (bad : Bool) :
    (∀ n ≤ 26, (undrainedRun merge bad).state n = finiteReleaseState merge bad n ∧
      (undrainedRun merge bad).sender n = finiteReleaseSender n) ∧
    (∀ n < 26, (undrainedRun merge bad).owner n = finiteReleaseOwner n ∧
      (undrainedRun merge bad).event n = finiteReleaseEvent bad n ∧
      (undrainedRun merge bad).senderEvent n = finiteReleaseSenderEvent n) :=
  let init := finiteTailInitial merge bad
  (undrainedPrefix merge bad).joinBefore (finiteTail merge bad) init.1 init.2.1 init.2.2

private theorem finiteAfter (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (after : 26 ≤ n) :
    (undrainedRun merge bad).owner n = .daemon ∧ (undrainedRun merge bad).event n = .fleet .tick ∧
      (undrainedRun merge bad).senderEvent n = none := by
  let p := undrainedPrefix merge bad
  let t := finiteTail merge bad
  let init := finiteTailInitial merge bad
  let k := n - 26
  have shift : n = 26 + k := by dsimp [k]; omega
  rw [shift]
  exact ⟨(p.joinOwnerAtTail t init.1 init.2.1 init.2.2 k).trans (by cases bad <;> rfl),
    (p.joinEventAtTail t init.1 init.2.1 init.2.2 k).trans (by cases bad <;> rfl),
    (p.joinSenderEventAtTail t init.1 init.2.1 init.2.2 k).trans (by cases bad <;> rfl)⟩

@[local simp] private theorem finiteOwner (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (undrainedRun merge bad).owner n = if n < 26 then finiteReleaseOwner n else .daemon := by
  split
  · exact ((finiteBefore merge bad).2 n (by assumption)).1
  · exact (finiteAfter merge bad n (by omega)).1

@[local simp] private theorem finiteEvent (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (undrainedRun merge bad).event n = if n < 26 then finiteReleaseEvent bad n else .fleet .tick := by
  split
  · exact ((finiteBefore merge bad).2 n (by assumption)).2.1
  · exact (finiteAfter merge bad n (by omega)).2.1

@[local simp] private theorem finiteWire (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (undrainedRun merge bad).senderEvent n = if n < 26 then finiteReleaseSenderEvent n else none := by
  split
  · exact ((finiteBefore merge bad).2 n (by assumption)).2.2
  · exact (finiteAfter merge bad n (by omega)).2.2

private def finiteReleaseCommands : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility grantLaunchVerdict)
  | 6 => some (.senderAccepted (.grant 3))
  | 8 => some (.releaseBegin 1)
  | 9 => some (.releaseQueued 2 actor)
  | 10 => some (.releaseEnd 1)
  | 14 => some (.releaseEnd 2)
  | 17 => some (.ready 3)
  | 19 => some (.agent StopCleanup.submit)
  | 24 => some (.senderAccepted (.terminal 8))
  | _ => none

def undrainedInputs : InputTrace := FairContinuation.sampleScript finiteReleaseCommands (fun _ => true) {}

@[local simp] private theorem finiteInput (n : Nat) : undrainedInputs.at n = finiteReleaseCommands n := by
  simp [undrainedInputs]

attribute [local simp] timedEvent RuleRunner.Event.capturedFleet NativeDuties.Event.timedEvent
attribute [local simp] nativeInputAt Input.isNativeIntake DispatchCommand Seen Nat.add_assoc
attribute [local simp] finiteReleaseOwner finiteReleaseEvent finiteReleaseSenderEvent
attribute [local simp] releasePrefixOwner releasePrefixEvent releasePrefixSenderEvent finiteReleaseCommands
attribute [local simp] releaseSample StopCleanup.submit StopCleanup.answer CloseCleanup.releaseEvent
attribute [local simp] RuleRunner.EligibilityVerdict.event grantLaunchOwner

@[local simp] private theorem finiteBootCreate :
    grantLaunchEvent 0 = .fleet (.base (.engine (.engine (.create 0)))) := rfl
@[local simp] private theorem finiteBootEligibility : grantLaunchEvent 1 = .eligibility grantLaunchVerdict := rfl
@[local simp] private theorem finiteBootReserve :
    grantLaunchEvent 2 = .fleet (.base (.admission (.reserve 3))) := rfl
@[local simp] private theorem finiteBootGrant :
    grantLaunchEvent 3 = .fleet (.base (.admission (.reply 3))) := rfl
@[local simp] private theorem finiteBootIntent : grantLaunchEvent 4 = .fleet (.start key 3) := rfl

local macro "finite_index " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | tail)

@[local simp] private theorem finiteAfterTape (n : Nat) :
    ¬ n + 26 < 26 := by omega

local macro "finite_outside " n:Lean.Parser.Tactic.elimTarget "," b:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| finite_index $n <;> cases $b <;> simp (disch := omega))

private theorem finiteLimits (merge : OpaqueMerge.State) (bad : Bool) :
    ((undrainedRun merge bad).state 0).native.limits = some undrainedInputs.limits := by
  rw [((finiteBefore merge bad).1 0 (by decide)).1]
  rfl

set_option maxHeartbeats 1000000 in
private theorem finiteFits (merge : OpaqueMerge.State) (bad : Bool) :
    FitsInputs (undrainedRun merge bad) undrainedInputs := by
  unfold FitsInputs NativeInputsFit
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_,
    ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    FairContinuation.sampleScriptDelivers (fun _ _ _ _ => rfl), FairContinuation.sampleScriptListed,
    FairContinuation.sampleScriptOrdered, finiteLimits merge bad⟩
  · intro n entry; finite_outside n, bad
  · intro n entry
    finite_outside n, bad <;> (intro _ same; cases same <;> simp_all)
  · intro n id; finite_outside n, bad
  · intro n stop; finite_outside n, bad
  · intro n id
    finite_outside n, bad
    all_goals
      intro same
      subst id
      exact ⟨17, by decide, rfl⟩
  · intro n ask; finite_outside n, bad
  · intro n ep
    finite_outside n, bad
    all_goals
      intro fixed
      subst ep
      first
      | exact Or.inl rfl
      | exact ⟨9, by decide, actor, rfl, rfl, rfl⟩
      | exact Or.inr ⟨9, by decide, actor, rfl, rfl, rfl⟩
  · intro n ep; finite_outside n, bad
  · intro n id; finite_outside n, bad
  · intro n; finite_outside n, bad
  · intro n e; finite_outside n, bad
  · intro n req; finite_outside n, bad
  · intro n req; finite_outside n, bad
  · intro n req; finite_outside n, bad
  · intro n e; finite_outside n, bad
  · intro n e
    finite_outside n, bad <;> (intro same; cases same; trivial)

set_option maxHeartbeats 450000 in
theorem undrainedRunCausal (merge : OpaqueMerge.State) (bad : Bool) :
    CausalInputs (undrainedRun merge bad) undrainedInputs := by
  refine ⟨finiteFits merge bad, ?_, ?_, ?_⟩
  · intro n id
    finite_outside n, bad
    · intro equal
      subst id
      exact ⟨12, by decide, key, rfl, rfl, rfl⟩
    · intro equal
      subst id
      exact ⟨16, by decide, key, rfl, rfl, rfl⟩
  · intro n stop; finite_outside n, bad
  · intro n req
    finite_outside n, bad
    all_goals
      intro equal
      subst req
      first
      | exact ⟨6, Nat.le_refl _, by intro impossible; cases impossible⟩
      | exact ⟨24, Nat.le_refl _, by intro impossible; cases impossible⟩

private theorem finiteBoots (merge : OpaqueMerge.State) (bad : Bool) : Boots (undrainedRun merge bad) := by
  have atBoot := (finiteBefore merge bad).1 0 (by decide)
  unfold Boots
  dsimp only
  rw [atBoot.1, atBoot.2]
  exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ impossible; cases impossible),
    (by intro _ impossible; cases impossible), rfl, rfl⟩

private theorem finiteOrigin (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (candidate : StartClock)
    (written : StartWritten (undrainedRun merge bad) n 3 candidate) : n = 4 := by
  have missing := written.1
  have allocated := written.2.1
  by_cases before : n < 26
  · rw [((finiteBefore merge bad).1 n (by omega)).1] at missing
    rw [((finiteBefore merge bad).1 (n + 1) (by omega)).1] at allocated
    finite_index n
    all_goals first
      | rfl
      | omega
      | (exfalso; change (none : Option StartClock) = some candidate at allocated; cases allocated)
      | (exfalso; cases bad <;> change some ticket = none at missing <;> cases missing)
  · let idx := n - 26
    have shift : n = 26 + idx := by dsimp [idx]; omega
    let init := finiteTailInitial merge bad
    have frame := (undrainedPrefix merge bad).joinStateAtTail (finiteTail merge bad)
      init.1 init.2.1 init.2.2 idx
    change (undrainedRun merge bad).state (26 + idx) = (finiteTail merge bad).state idx at frame
    rw [shift, frame] at missing
    cases bad <;> change some ticket = none at missing <;> cases missing

private theorem finiteMode (merge : OpaqueMerge.State) (bad : Bool) :
    (project (undrainedRun merge bad) undrainedInputs).attemptMode 3 = 0 := by
  let r := undrainedRun merge bad
  let observed := fun epoch => ∃ n candidate x, StartWritten r n 3 candidate ∧
    (world (r.state n)).dispatch.issues candidate.key.issue = some x ∧ x.modeEpoch = epoch
  classical
  change (if h : ∃ epoch, observed epoch then some (Classical.choose h) else none).getD 0 = 0
  split
  · rename_i origins
    obtain ⟨n, candidate, row, written, found, stamp⟩ := Classical.choose_spec origins
    have atEdge := finiteOrigin merge bad n candidate written
    subst n
    have stored := written.2.1
    change some ticket = some candidate at stored
    have same := Option.some.inj stored
    subst candidate
    change some issue = some row at found
    have fixed := Option.some.inj found
    subst row
    exact stamp.symm
  · rfl

private theorem finiteOwedAtGap (merge : OpaqueMerge.State) (bad : Bool) :
    ¬ StartNoLongerOwed (undrainedRun merge bad) (project (undrainedRun merge bad) undrainedInputs) 12 3 key := by
  rintro (notCurrent | ⟨row, seen, mismatch⟩ | ⟨i, cancelled⟩)
  · exact notCurrent ⟨issue, rfl, rfl, Or.inl rfl⟩
  · change some issue = some row at seen
    have same := Option.some.inj seen
    subst row
    exact mismatch (finiteMode merge bad).symm
  · cases bad <;> cases cancelled

private theorem finiteSendAvailability (merge : OpaqueMerge.State) :
    let r := undrainedRun merge true
    JointLaunchAvailability r (project r undrainedInputs) (.send 3 ticket) := by
  dsimp only
  intro first recurrent k later
  have after : first ≤ max k 26 := Nat.le_trans later (Nat.le_max_left ..)
  obtain ⟨m, future, available⟩ := recurrent (max k 26) after
  have past : 26 ≤ m := Nat.le_trans (Nat.le_max_right k 26) future
  let j := m - 26
  have t : m = 26 + j := by dsimp [j]; omega
  have init := finiteTailInitial merge true
  have atTail : (undrainedRun merge true).state (26 + j) = (finiteTail merge true).state j :=
    (undrainedPrefix merge true).joinStateAtTail (finiteTail merge true) init.1 init.2.1 init.2.2 j
  have found := available.1.2.2.2
  change (world ((undrainedRun merge true).state m)).daemon.attempts 3 = some _ at found
  rw [t, atTail] at found
  change (world (secondClean merge true)).daemon.attempts 3 = some ⟨ticket.key, ticket.role, .pending⟩ at found
  cases (secondSettled merge true).attemptsEnded 3 _ found

private theorem finiteOwedAtNextPause (merge : OpaqueMerge.State) :
    ¬ StartNoLongerOwed (undrainedRun merge true) (project (undrainedRun merge true) undrainedInputs) 13 3 key := by
  rintro (notCurrent | ⟨row, seen, mismatch⟩ | ⟨i, cancelled⟩)
  · exact notCurrent ⟨issue, rfl, rfl, Or.inl rfl⟩
  · change some issue = some row at seen
    have same := Option.some.inj seen
    subst row
    exact mismatch (finiteMode merge true).symm
  · cases cancelled

private theorem undrainedRefutes (merge : OpaqueMerge.State) :
    ¬ ReleaseProgress (undrainedRun merge true) (project (undrainedRun merge true) undrainedInputs) :=
  undrainedTicketBreaksReleaseProgress (n := 11) (episode := 1) (id := 3) (ticket := ticket)
    rfl rfl ⟨rfl, rfl, rfl, rfl⟩ (finiteOwedAtGap merge true) (finiteSendAvailability merge)
    ⟨13, by decide, (by intro impossible; cases impossible), fun m after before => by
      have onlySample : m = 12 := by omega
      subst m
      exact ⟨(fun sent => by cases sent.1), finiteOwedAtNextPause merge,
        (by intro impossible; cases impossible)⟩⟩

private theorem undrainedFault : SingleFault skipsDrain := by
  unfold SingleFault
  left
  refine ⟨by decide, ?_⟩
  intro property member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with h | h | h | h | h | h | h | h | h | h | h | h | h | h | h <;>
    subst property <;> exact fun mismatch => mismatch rfl

private def finiteMerge : OpaqueMerge.State := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
private noncomputable def finiteGood : Runner Original := undrainedRun finiteMerge false
private noncomputable def finiteBad : Runner skipsDrain := undrainedRun finiteMerge true
private def finiteProbe : Nat × SessionId × StartClock := (1, 3, ticket)

private theorem finiteSharedStates :
    ∀ n ≤ 11, finiteGood.state n = finiteBad.state n ∧ finiteGood.sender n = finiteBad.sender n := by
  intro n before
  have within : n ≤ 26 := by omega
  obtain ⟨a, c⟩ := (finiteBefore finiteMerge false).1 n within
  obtain ⟨b, d⟩ := (finiteBefore finiteMerge true).1 n within
  change (undrainedRun finiteMerge false).state n = (undrainedRun finiteMerge true).state n ∧
    (undrainedRun finiteMerge false).sender n = (undrainedRun finiteMerge true).sender n
  rw [a, b, c, d]
  have shared : n ≤ 12 := by omega
  simp only [finiteReleaseState, shared, ite_true, and_self]

private theorem finiteSharedEvents :
    ∀ n < 11, finiteGood.owner n = finiteBad.owner n ∧ finiteGood.event n = finiteBad.event n ∧
      finiteGood.senderEvent n = finiteBad.senderEvent n := by
  intro n before
  have within : n < 26 := by omega
  obtain ⟨o, e, s⟩ := (finiteBefore finiteMerge false).2 n within
  obtain ⟨o', e', s'⟩ := (finiteBefore finiteMerge true).2 n within
  have same : finiteReleaseEvent false n = finiteReleaseEvent true n := by
    have shared : n < 12 := by omega
    simp only [finiteReleaseEvent, shared, ite_true]
  exact ⟨o.trans o'.symm, e.trans (same.trans e'.symm), s.trans s'.symm⟩

private theorem finiteGoodOutcome :
    ∃ m > 11, StartSent finiteGood m finiteProbe.2.1 finiteProbe.2.2.key ∧
      ∀ k, 11 < k → k ≤ m → (fleet (finiteGood.state k)).release = .ready finiteProbe.1 := by
  refine ⟨12, by decide, ⟨rfl, rfl, rfl⟩, ?_⟩
  intro k after before
  have sample : k = 12 := by omega
  subst k; rfl

private theorem finiteBadOutcome :
    ∃ m > 11, (∃ next, Seen finiteBad m (.beginRelease next)) ∧
      ∀ k, 11 < k → k ≤ m → PendingStart (finiteBad.state k) finiteProbe.2.1 finiteProbe.2.2 ∧
        ¬ StartSent finiteBad k finiteProbe.2.1 finiteProbe.2.2.key ∧
        ¬ StartNoLongerOwed finiteBad (project finiteBad undrainedInputs) k finiteProbe.2.1 finiteProbe.2.2.key := by
  refine ⟨12, by decide, ⟨2, rfl⟩, ?_⟩
  intro k after before
  have sample : k = 12 := by omega
  subst k
  exact ⟨⟨rfl, rfl, rfl, rfl⟩, (by intro sent; cases sent.1), finiteOwedAtGap finiteMerge true⟩

/-- Both arms genuinely reach fair, causally matched runs. The universal
original is supplied by the approved R9 proof, not by this fixture. -/
theorem undrainedPauseOfReleaseProgress (original : CertifiedOriginal Temporal ReleaseProgress) :
    r12_13_undrainedPause skipsDrain := by
  have goodBoot := finiteBoots finiteMerge false
  have badBoot := finiteBoots finiteMerge true
  have goodCausal := undrainedRunCausal finiteMerge false
  have badCausal := undrainedRunCausal finiteMerge true
  have goodFair := undrainedRunFair finiteMerge false
  have badFair := undrainedRunFair finiteMerge true
  have arrive : CausalArrivals finiteGood finiteBad undrainedInputs undrainedInputs :=
    ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
      fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩
  exact ⟨undrainedFault, original, finiteGood, finiteBad, undrainedInputs, undrainedInputs, 11, finiteProbe,
    goodBoot, badBoot, goodCausal, badCausal, rfl, ⟨rfl, rfl, fun _ _ => rfl, fun _ _ _ _ _ _ => Iff.rfl⟩,
    arrive, finiteSharedStates, finiteSharedEvents, goodFair, badFair,
    ⟨rfl, ⟨rfl, rfl, rfl, rfl⟩, finiteOwedAtGap finiteMerge false⟩,
    ⟨rfl, ⟨rfl, rfl, rfl, rfl⟩, finiteOwedAtGap finiteMerge true⟩,
    finiteGoodOutcome, finiteBadOutcome, original finiteGood undrainedInputs goodBoot goodCausal goodFair,
    undrainedRefutes finiteMerge⟩

#print axioms undrainedPauseOfReleaseProgress

private structure LivePause (s : RuleRunner.State) (episode : Nat) : Prop where
  active : (fleet s).release = .active episode
  owner : (timed s).releaseActor = some actor
  noQueue : s.native.pendingRelease = none
  limits : s.native.limits = some {}
  unattached : s.modeIssue = none
  ungapped : s.gap = none
  quiet : s.native.pendingInput = none
  sentAlready : ∀ id clock, (timed s).pending id clock → (timed s).sent id ≠ none
  heldLive : ∀ k, (fleet s).admission.wanted k → LiveOrReplacing (world s) k
  noWork : ∀ i req, (world s).dispatch.work i req = none

private theorem livePauseCanStart {s : RuleRunner.State} {ep : Nat} (h : LivePause s ep) :
    (gapAfter (elapsed s) ep).fleet.canPauseForRelease := by
  right; right
  rintro (⟨id, clock, pending, unsent, _⟩ | ⟨k, _, wanted, blocked, _⟩ |
    ⟨k, req, work, _, _, _, found, _, _⟩)
  · exact h.sentAlready id clock pending unsent
  · exact blocked (h.heldLive k wanted)
  · change (world s).dispatch.work k.issue req = some work at found
    rw [h.noWork _ _] at found
    cases found

private theorem originalReleaseTick (s : RuleRunner.State) (cfg : s.native.limits = some {})
    (detached : s.modeIssue = none) (ungapped : s.gap = none) (quiet : s.native.pendingInput = none) :
    RuleRunner.Step Original s .daemon (.fleet .tick) (elapsed s) := by
  refine .fleet _ (.native (.tick _)) (by intro i missing; rw [detached] at missing; cases missing)
    ungapped trivial (.inl rfl) ?_ ?_
  · simp only [Rules.permitsNativeFleet, cfg]
    exact ⟨by simp [Rules.allowsNormal, quiet], trivial⟩
  · rw [Rules.permitsDrainFleet, cfg]
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible

private theorem livePauseTick (s : RuleRunner.State) (ep : Nat) (h : LivePause s ep) :
    RuleRunner.Step Original s .daemon (.fleet .tick) (elapsed s) :=
  originalReleaseTick s h.limits h.unattached h.ungapped h.quiet

private theorem liveTicked (s : RuleRunner.State) (ep : Nat) (h : LivePause s ep) : LivePause (elapsed s) ep := by
  refine ⟨h.active, h.owner, ?_, h.limits, h.unattached, h.ungapped, h.quiet, h.sentAlready, h.heldLive, h.noWork⟩
  simp [elapsed, capture, NativeState.captureFleet, NativeState.afterFleet, h.noQueue]

private theorem originalReleaseConcludes (s : RuleRunner.State) (ep : Nat)
    (active : (fleet s).release = .active ep) (owner : (timed s).releaseActor = some actor)
    (configured : s.native.limits = some {}) (detached : s.modeIssue = none)
    (ungapped : s.gap = none) (quiet : s.native.pendingInput = none) :
    RuleRunner.Step Original (ended s ep) .daemon (.fleet (.finishRelease ep)) (gapAfter s ep) := by
  have cfg : (ended s ep).native.limits = some {} := by
    simp [ended, queueNext, NativeState.recordReleaseEnd, active, configured]
  have done : (ended s ep).native.releaseEnds ep = some () := by
    simp [ended, queueNext, NativeState.recordReleaseEnd, active, put]
  refine .fleet _ (.native (.finishRelease _ _ _ _ owner (.releaseFinished _ _ active)))
    (by intro i missing; change s.modeIssue = some i at missing; rw [detached] at missing; cases missing)
    ungapped trivial (.inl rfl) ?_ ?_
  · simp only [Rules.permitsNativeFleet, cfg]
    exact ⟨by simp [Rules.allowsNormal, ended, queueNext, NativeState.recordReleaseEnd, active, quiet], done⟩
  · rw [Rules.permitsDrainFleet, cfg]
    exact releaseFrame (.inr ⟨ep, rfl⟩) rfl

private theorem livePauseConcludes (s : RuleRunner.State) (ep : Nat) (h : LivePause s ep) :
    RuleRunner.Step Original (ended (elapsed s) ep) .daemon (.fleet (.finishRelease ep)) (gapAfter (elapsed s) ep) :=
  originalReleaseConcludes (elapsed s) ep h.active h.owner h.limits h.unattached h.ungapped h.quiet

private theorem livePauseRestarts (s : RuleRunner.State) (ep : Nat) (h : LivePause s ep) :
    RuleRunner.Step Original (gapAfter (elapsed s) ep) .daemon (.fleet (.beginRelease (ep + 1)))
      (nextPause (elapsed s) ep) := by
  have before := liveTicked s ep h
  have queued : (gapAfter (elapsed s) ep).native.pendingRelease = some (ep + 1, actor) := by
    simp [gapAfter, ended, queueNext, capture, NativeState.captureFleet, NativeState.afterFleet,
      NativeState.recordReleaseEnd, setRelease, before.active]
  have cfg : (gapAfter (elapsed s) ep).native.limits = some {} := by
    simp [gapAfter, ended, queueNext, capture, NativeState.captureFleet, NativeState.afterFleet,
      NativeState.recordReleaseEnd, setRelease, before.active, before.limits]
  have quiet : (gapAfter (elapsed s) ep).native.pendingInput = none := by
    simp [gapAfter, ended, queueNext, capture, NativeState.captureFleet, NativeState.afterFleet,
      NativeState.recordReleaseEnd, setRelease, before.active, before.quiet]
  refine .fleet _ (.native (.beginRelease _ _ actor _ (livePauseCanStart h)
    (.releaseBegan _ _ _ rfl (Nat.lt_succ_self _))))
    (by intro i missing; change s.modeIssue = some i at missing; rw [h.unattached] at missing; cases missing)
    h.ungapped trivial (.inl rfl) ?_ ?_
  · simp only [Rules.permitsNativeFleet, cfg]
    exact ⟨by simp [Rules.allowsNormal, quiet], .inr ⟨actor, queued, rfl⟩⟩
  · rw [Rules.permitsDrainFleet, cfg]
    exact releaseFrame (.inl ⟨ep + 1, rfl⟩) rfl

private theorem livePausePreserves (s : RuleRunner.State) (ep : Nat) (h : LivePause s ep) :
    LivePause (nextPause (elapsed s) ep) (ep + 1) := by
  have before := liveTicked s ep h
  refine ⟨rfl, rfl, ?_, ?_, h.unattached, h.ungapped, ?_, h.sentAlready, h.heldLive, h.noWork⟩
  · simp [nextPause, gapAfter, ended, queueNext, capture, NativeState.captureFleet, NativeState.afterFleet,
      NativeState.recordReleaseEnd, setRelease, before.active]
  · simp [nextPause, gapAfter, ended, queueNext, capture, NativeState.captureFleet, NativeState.afterFleet,
      NativeState.recordReleaseEnd, setRelease, before.active, before.limits]
  · simp [nextPause, gapAfter, ended, queueNext, capture, NativeState.captureFleet, NativeState.afterFleet,
      NativeState.recordReleaseEnd, setRelease, before.active, before.quiet]

private theorem connectedLivePause (merge : OpaqueMerge.State) : LivePause (connectedAtPause merge) 2 := by
  refine ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, ?_, ?_, fun _ _ => rfl⟩
  · intro id clock live
    by_cases same : id = 3
    · subst id; intro unsent; cases unsent
    · have written := live.1
      change put (fun _ : SessionId => none) 3 (some ticket) id = some clock at written
      simp [put, same] at written
  · intro k wanted
    obtain ⟨_, r, member, rKey, _, _⟩ := wanted
    change r ∈ [CloseCleanup.reservation] at member
    rw [List.mem_singleton] at member
    subst r
    change key = k at rKey
    subst k
    exact ⟨3, { pending with phase := .running }, rfl, rfl, rfl, .inl rfl⟩

private def liveRepeats (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => connectedAtPause merge
  | n + 1 => nextPause (elapsed (liveRepeats merge n)) (2 + n)

private theorem liveRepeatsFrame (merge : OpaqueMerge.State) (n : Nat) : LivePause (liveRepeats merge n) (2 + n) := by
  induction n with
  | zero => exact connectedLivePause merge
  | succ n ih => exact livePausePreserves _ _ ih

/-- After serving the first real send, the original can consume the same
queued pause and matching end pattern forever. No later round reopens
the already settled first-turn ticket. -/
theorem configuredOriginalRepeatsRelease (merge : OpaqueMerge.State) :
    ∃ active ticked queued marked gap : Nat → RuleRunner.State,
      active 0 = connectedAtPause merge ∧ ∀ n,
      RuleRunner.Step Original (active n) .daemon (.fleet .tick) (ticked n) ∧
      RuleRunner.Step Original (ticked n) .daemon (.queueRelease (2 + n + 1) actor) (queued n) ∧
      RuleRunner.Step Original (queued n) .daemon (.releaseEndInput (2 + n)) (marked n) ∧
      RuleRunner.Step Original (marked n) .daemon (.fleet (.finishRelease (2 + n))) (gap n) ∧
      RuleRunner.Step Original (gap n) .daemon (.fleet (.beginRelease (2 + n + 1))) (active (n + 1)) := by
  refine ⟨liveRepeats merge, fun n => elapsed (liveRepeats merge n),
    fun n => queueNext (elapsed (liveRepeats merge n)) (2 + n),
    fun n => ended (elapsed (liveRepeats merge n)) (2 + n),
    fun n => gapAfter (elapsed (liveRepeats merge n)) (2 + n), rfl, ?_⟩
  intro n
  have live := liveRepeatsFrame merge n
  have ticked := liveTicked _ _ live
  exact ⟨livePauseTick _ _ live, .queueRelease _ _ _ _ ticked.active (Nat.lt_succ_self _) ticked.noQueue,
    .releaseEndInput _ _, livePauseConcludes _ _ live, livePauseRestarts _ _ live⟩

#print axioms configuredOriginalRepeatsRelease

private theorem liveIdleScope (merge : OpaqueMerge.State) : NativeChoice.idleScope (connectedAtPause merge).fleet key := by
  refine ⟨⟨issue, rfl, rfl, .inl rfl⟩,
    ⟨CloseCleanup.reservation, List.mem_cons_self .., rfl, .inr ⟨⟨0, 2⟩, rfl⟩⟩, ?_, ?_, ?_⟩
  · intro i ask none
    cases none
  · intro i req none
    cases none
  · intro duty openDuty
    cases duty with
    | work id =>
      obtain ⟨_, absent, _⟩ := openDuty
      cases absent
    | refusal id =>
      obtain ⟨_, absent, _⟩ := openDuty
      cases absent
    | parent id =>
      obtain ⟨_, _, ⟨_, absent⟩, _⟩ := openDuty
      cases absent

private theorem notReadyAtPause (merge : OpaqueMerge.State) :
    ¬ NativeChoice.ready (readyAtPause merge).fleet key := by
  rintro ⟨_, id, authority, _⟩
  cases authority

private theorem actualLiveChoice (merge : OpaqueMerge.State) :
    ∃ since, (connectedAtPause merge).native.choice.candidate key since := by
  have ready : NativeChoice.ready (connectedAtPause merge).fleet key :=
    ⟨liveIdleScope merge, 3, rfl, rfl⟩
  change ∃ since, (NativeChoice.State.capture (readyAtPause merge).native.choice
    (readyAtPause merge).fleet (readyFleet (readyAtPause merge))).candidate key since
  by_cases old : ∃ since, (readyAtPause merge).native.choice.candidate key since
  · obtain ⟨since, known⟩ := old
    exact ⟨since, .inl ⟨known, ready.1⟩⟩
  · exact ⟨0, .inr ⟨ready, notReadyAtPause merge, fun since seen => old ⟨since, seen⟩, rfl⟩⟩

private def openReleaseChoice (merge : OpaqueMerge.State) (since : Nat) : RuleRunner.State :=
  let s := connectedAtPause merge
  { s with
    fleet := NativeChoice.openOwed s.fleet key 30 since 1
    native := { s.native with choice := s.native.choice.openChoice key 30 } }

private theorem opensReleaseChoice (merge : OpaqueMerge.State) :
    ∃ since, RuleRunner.Step Original (connectedAtPause merge) .dispatch (.openChoice key 30)
      (openReleaseChoice merge since) := by
  obtain ⟨since, seen⟩ := actualLiveChoice merge
  let s := connectedAtPause merge
  have configured : s.native.limits = some ({} : NativeTiming.Limits) := rfl
  have idle : NativeChoice.idleScope s.fleet key := liveIdleScope merge
  have fresh : NativeDuties.FreshOwed s.native.duties s.fleet 30 := ⟨rfl, rfl⟩
  have undecided : (world s).dispatch.decided 30 = none := rfl
  have step : RuleRunner.Step Original s .dispatch (.openChoice key 30)
      (openReleaseChoice merge since) :=
    .openChoice s key 30 since {} configured seen idle fresh undecided
  exact ⟨since, step⟩

private def readReleaseChoice (merge : OpaqueMerge.State) (since : Nat) : RuleRunner.State :=
  let s := openReleaseChoice merge since
  let next := { s.native.duties with reads := put s.native.duties.reads (.work 30, 3) (some key) }
  { s with native := s.native.captureDutyInput next s.native.finalization (.work 30) 3 s.fleet.now }

private theorem readsReleaseChoice (merge : OpaqueMerge.State) (since : Nat) :
    RuleRunner.Step Original (openReleaseChoice merge since) .daemon (.dutyInput (.work 30) 3)
      (readReleaseChoice merge since) := by
  let s := openReleaseChoice merge since
  have owed : NativeDuties.Open s.fleet key (.work 30) := ⟨⟨key, since, since + 1⟩, rfl, rfl, rfl⟩
  have read : NativeDuties.Step s.native.duties s.fleet s.native.finalization .daemon (.delivery (.work 30) 3)
      (readReleaseChoice merge since).native.duties s.fleet s.native.finalization :=
    .delivery _ _ _ _ _ key owed ⟨issue, rfl, rfl, .inl rfl⟩ ⟨rfl, rfl⟩ ⟨rfl, trivial⟩
  refine .dutyInput _ (.deliver read) (by intro _ impossible; cases impossible) (.inr ?_)
  intro k written _
  have same : key = k := Option.some.inj written
  subst k
  exact .inl ⟨⟨issue, rfl, rfl, rfl, rfl, rfl⟩, .inl rfl⟩

/-- The running architect in the original arm opens and reads its real
idle-choice duty; the pending architect in the mutant cannot read it. -/
theorem configuredOriginalChoiceRead (merge : OpaqueMerge.State) :
    ∃ s t : RuleRunner.State,
      RuleRunner.Step Original (connectedAtPause merge) .dispatch (.openChoice key 30) s ∧
      RuleRunner.Step Original s .daemon (.dutyInput (.work 30) 3) t ∧
      t.native.duties.reads (.work 30, 3) = some key := by
  obtain ⟨since, opens⟩ := opensReleaseChoice merge
  exact ⟨_, _, opens, readsReleaseChoice merge since, rfl⟩

#print axioms configuredOriginalChoiceRead

private def nudgedReleaseState (s : RuleRunner.State) (time : Nat) : RuleRunner.State :=
  let f := s.fleet.fleet
  let w := world s
  let w := { w with daemon := { w.daemon with nudged := put w.daemon.nudged 30 (some time) } }
  let t := { s.fleet with fleet := { f with engine := { f.engine with world := w } } }
  capture s (.base (.engine (.engine (.nudgeArchitect 30)))) t

private theorem nudgeRelease {s : RuleRunner.State} {ep since : Nat} (h : LivePause s ep)
    (debt : (world s).dispatch.obligations 30 = some ⟨key, since, since + 1⟩)
    (due : since + 1 ≤ s.fleet.now) (openDuty : (world s).dispatch.decided 30 = none)
    (fresh : (world s).daemon.nudged 30 = none)
    (live : (world s).daemon.attempts 3 = some ⟨key, .architect, .running⟩)
    (writer : s.fleet.current key ∧ (world s).currentArchitect key 3 ∧
      s.nativeStampedArchitect key 3 ∧ ¬ s.pendingInheritedWorkerNudge 30) :
    RuleRunner.Step Original s .daemon (.fleet (.base (.engine (.engine (.nudgeArchitect 30)))))
      (nudgedReleaseState s s.fleet.now) := by
  let t := (nudgedReleaseState s s.fleet.now).fleet
  have move : TimedFleet.Step s.fleet .daemon (.base (.engine (.engine (.nudgeArchitect 30)))) t :=
    .base s.fleet .daemon _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.nudgeArchitect _ 30 s.fleet.now ⟨key, since, since + 1⟩ 3 debt openDuty due fresh live) rfl) trivial trivial)
      trivial trivial
  refine .fleet s (.native move) (by intro i bad; rw [h.unattached] at bad; cases bad)
    h.ungapped trivial (.inl rfl) ?_ ?_
  · simp only [Rules.permitsNativeFleet, h.limits]
    refine ⟨by simp [Rules.allowsNormal, h.quiet],
      ⟨⟨key, since, since + 1⟩, 3, debt, openDuty, writer.1, writer.2.1, writer.2.2.1⟩,
      ?_, writer.2.2.2, trivial⟩
    change put (world s).daemon.nudged 30 (some s.fleet.now) 30 = some s.fleet.now
    simp [put]
  · rw [Rules.permitsDrainFleet, h.limits]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible

private def steppedClock (s : RuleRunner.State) : Nat → RuleRunner.State
  | 0 => s
  | n + 1 => elapsed (steppedClock s n)

private theorem choiceReadIsLive (merge : OpaqueMerge.State) (since : Nat) :
    LivePause (readReleaseChoice merge since) 2 := by
  have earlier := connectedLivePause merge
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, earlier.sentAlready, earlier.heldLive, earlier.noWork⟩

private theorem choiceClockFrame (merge : OpaqueMerge.State) (since n : Nat) :
    LivePause (steppedClock (readReleaseChoice merge since) n) 2 := by
  induction n with
  | zero => exact choiceReadIsLive merge since
  | succ n ih => exact liveTicked _ _ ih

private theorem choiceClockValues (merge : OpaqueMerge.State) (since n : Nat) :
    let s := steppedClock (readReleaseChoice merge since) n
    s.fleet.now = n ∧ (world s).dispatch.obligations 30 = some ⟨key, since, since + 1⟩ ∧
      (world s).dispatch.decided 30 = none ∧ (world s).daemon.nudged 30 = none ∧
      (world s).daemon.attempts 3 = some ⟨key, .architect, .running⟩ := by
  induction n with
  | zero => exact ⟨rfl, rfl, rfl, rfl, rfl⟩
  | succ n ih =>
    obtain ⟨clock, other⟩ := ih
    refine ⟨?_, other⟩
    exact congrArg (fun t => t + 1) clock

private theorem choiceNudgeWriter (merge : OpaqueMerge.State) (since n : Nat) :
    let s := steppedClock (readReleaseChoice merge since) n
    s.fleet.current key ∧ (world s).currentArchitect key 3 ∧
      s.nativeStampedArchitect key 3 ∧ ¬ s.pendingInheritedWorkerNudge 30 := by
  induction n with
  | zero =>
    exact ⟨⟨issue, rfl, rfl, .inl rfl⟩, ⟨rfl, rfl⟩,
      ⟨⟨issue, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩, (by rintro ⟨_, _, _, absent, _⟩; cases absent)⟩
  | succ n previous =>
    let s := steppedClock (readReleaseChoice merge since) n
    have drain : (elapsed s).native.drain = s.native.drain := by
      unfold elapsed capture NativeState.captureFleet
      split
      · exact NativeDrain.afterFleetUnchanged (by rintro _ ⟨kind, _⟩; cases kind <;> exact ⟨rfl, rfl⟩)
      · rfl
    change (elapsed s).fleet.current key ∧ (world (elapsed s)).currentArchitect key 3 ∧
      (elapsed s).nativeStampedArchitect key 3 ∧ ¬ (elapsed s).pendingInheritedWorkerNudge 30
    obtain ⟨current, architect, stamped, noInherited⟩ := previous
    refine ⟨current, architect, ?_, ?_⟩
    · unfold State.nativeStampedArchitect
      rw [drain]
      exact stamped
    · unfold State.pendingInheritedWorkerNudge
      rw [drain]
      exact noInherited

/-- Read the actual choice duty, advance to its due time, and nudge once.
The later replacement must preserve this observed debt, not replace it by
a fresh decision or by an outside command that the mutant cannot handle. -/
theorem configuredOriginalChoiceNudge (merge : OpaqueMerge.State) :
    ∃ (since : Nat) (s t : RuleRunner.State), RuleRunner.Step Original (connectedAtPause merge) .dispatch (.openChoice key 30)
      (openReleaseChoice merge since) ∧
      RuleRunner.Step Original (openReleaseChoice merge since) .daemon (.dutyInput (.work 30) 3)
        (readReleaseChoice merge since) ∧
      RuleRunner.Path Original (readReleaseChoice merge since) s ∧
      RuleRunner.Step Original s .daemon (.fleet (.base (.engine (.engine (.nudgeArchitect 30))))) t ∧
      (world t).daemon.nudged 30 = some (since + 1) := by
  obtain ⟨since, opens⟩ := opensReleaseChoice merge
  let source := readReleaseChoice merge since
  let due := steppedClock source (since + 1)
  have ticks (n : Nat) : RuleRunner.Path Original source (steppedClock source n) := by
    induction n with
    | zero => exact .initial
    | succ n ih => exact .next ih (livePauseTick _ _ (choiceClockFrame merge since n))
  obtain ⟨time, debt, unacted, fresh, live⟩ := choiceClockValues merge since (since + 1)
  have dueNow : since + 1 ≤ due.fleet.now := Nat.le_of_eq time.symm
  exact ⟨since, due, nudgedReleaseState due due.fleet.now, opens, readsReleaseChoice merge since,
    ticks _, nudgeRelease (choiceClockFrame merge since _) debt dueNow unacted fresh live
      (choiceNudgeWriter merge since _), by
      change put (world due).daemon.nudged 30 (some due.fleet.now) 30 = some (since + 1)
      simp [put, show due.fleet.now = since + 1 from time]⟩

#print axioms configuredOriginalChoiceNudge

private def replacedReleaseChoice (s : RuleRunner.State) : RuleRunner.State :=
  { s with fleet := { s.fleet with
    fleet := s.fleet.afterFailure 3 ⟨key, .architect, s.fleet.now⟩ .endedWithoutAct } }

private def readerFrame (s : RuleRunner.State) :=
  (s.native.workers, s.native.drain, s.native.duties, s.native.firstDeliveryAt)

private theorem captureKeepsReaderFrame (s : RuleRunner.State) (t : TimedFleet.State) {e : TimedFleet.Event}
    (passive : e = .tick ∨ e = .base (.engine (.engine (.nudgeArchitect 30)))) :
    readerFrame (capture s e t) = readerFrame s := by
  have drain : s.native.drain.afterFleet s.fleet e t = s.native.drain := by
    apply NativeDrain.afterFleetUnchanged
    rintro i ⟨kind, id⟩
    rcases passive with rfl | rfl <;> cases kind <;> exact ⟨rfl, rfl⟩
  rcases passive with rfl | rfl <;> cases cfg : s.native.limits <;>
    simp [readerFrame, capture, NativeState.captureFleet, NativeState.afterFleet, NativeState.captureWorkerEnd,
      NativeDuties.State.captureFleet, cfg, drain]

private theorem steppedClockReaderFrame (s : RuleRunner.State) (n : Nat) :
    readerFrame (steppedClock s n) = readerFrame s := by
  induction n with
  | zero => rfl
  | succ n ih =>
    change readerFrame (elapsed (steppedClock s n)) = _
    exact (captureKeepsReaderFrame _ _ (.inl rfl)).trans ih

private theorem nudgedClockReaderFrame (s : RuleRunner.State) :
    readerFrame (elapsed (nudgedReleaseState s s.fleet.now)) = readerFrame s :=
  (captureKeepsReaderFrame _ _ (.inl rfl)).trans (captureKeepsReaderFrame _ _ (.inr rfl))

private theorem choiceReaderOrigin (merge : OpaqueMerge.State) (since : Nat) :
    let s := readReleaseChoice merge since
    s.native.workers.retained (30, since + 1) = none ∧
    s.native.duties.reads (.work 30, 3) = some key ∧
    s.native.firstDeliveryAt (.work 30, 3) = some 0 ∧
    s.native.drain.control 0 = none ∧
    (s.native.drain.rows 0).effects (.start, 3) = some ⟨3, .start, .a2, 0⟩ := by
  exact ⟨rfl, rfl, rfl, rfl, rfl⟩

private theorem replaceReleaseChoice (merge : OpaqueMerge.State) (since : Nat) :
    let prior := steppedClock (readReleaseChoice merge since) (since + 1)
    let nudged := nudgedReleaseState prior prior.fleet.now
    RuleRunner.Step Original nudged .daemon (.fleet .tick) (elapsed nudged) ∧
      RuleRunner.Step Original (elapsed nudged) .daemon (.replaceSilent 30 3)
        (replacedReleaseChoice (elapsed nudged)) := by
  dsimp only
  let prior := steppedClock (readReleaseChoice merge since) (since + 1)
  let nudged := nudgedReleaseState prior prior.fleet.now
  let due := elapsed nudged
  obtain ⟨time, debt, unacted, _, live⟩ := choiceClockValues merge since (since + 1)
  have frame := choiceClockFrame merge since (since + 1)
  have nudgedFrame : LivePause nudged 2 := by
    refine ⟨frame.active, frame.owner, ?_, frame.limits, frame.unattached, frame.ungapped, frame.quiet,
      frame.sentAlready, frame.heldLive, frame.noWork⟩
    change (prior.native.pendingRelease.bind fun queued =>
      match (fleet prior).release, (fleet prior).release with
      | .ready _, .active _ => none
      | _, _ => some queued) = none
    rw [frame.noQueue]
    rfl
  have ready : due.native.limits = some {} := (liveTicked _ _ nudgedFrame).limits
  have hasNudge : (world due).daemon.nudged 30 = some prior.fleet.now := by
    change put (world prior).daemon.nudged 30 (some prior.fleet.now) 30 = some prior.fleet.now
    simp [put]
  have issueSeen : (world due).dispatch.issues 0 = some issue := by
    have found (n : Nat) : (world (steppedClock (readReleaseChoice merge since) n)).dispatch.issues 0 = some issue := by
      induction n with
      | zero => rfl
      | succ _ ih => exact ih
    exact found _
  have current : due.fleet.current key := ⟨issue, issueSeen, rfl, .inl rfl⟩
  have authority : (world due).daemon.architectAuthority key = some 3 := by
    have preserved (n : Nat) : (world (steppedClock (readReleaseChoice merge since) n)).daemon.architectAuthority key =
      some 3 := by
      induction n with
      | zero => rfl
      | succ _ ih => exact ih
    exact preserved _
  have noWait : ¬ (world due).openPersonWait key := by
    have waits (n : Nat) :
        (world (steppedClock (readReleaseChoice merge since) n)).daemon.personWaits 0 = none := by
      induction n with
      | zero => rfl
      | succ _ ih => exact ih
    rintro ⟨id, ask, found, _⟩
    have known : (world due).daemon.personWaits key.issue = none := waits _
    rw [known] at found
    cases found
  have retained := choiceReaderOrigin merge since
  have captures : readerFrame due = readerFrame (readReleaseChoice merge since) :=
    (nudgedClockReaderFrame prior).trans (steppedClockReaderFrame _ _)
  have noRetained : due.native.workers.retained (30, since + 1) = none :=
    (congrArg (fun fields => fields.1.retained (30, since + 1)) captures).trans retained.1
  have reader : due.native.duties.reads (.work 30, 3) = some key :=
    (congrArg (fun fields => fields.2.2.1.reads (.work 30, 3)) captures).trans retained.2.1
  have delivery : due.native.firstDeliveryAt (.work 30, 3) = some 0 :=
    (congrArg (fun fields => fields.2.2.2 (.work 30, 3)) captures).trans retained.2.2.1
  have stamp : (due.native.drain.rows 0).effects (.start, 3) = some ⟨3, .start, .a2, 0⟩ :=
    (congrArg (fun fields => (fields.2.1.rows 0).effects (.start, 3)) captures).trans retained.2.2.2.2
  have control : due.native.drain.control 0 = none :=
    (congrArg (fun fields => fields.2.1.control 0) captures).trans retained.2.2.2.1
  have issued : (NativeDrain.world due.fleet).dispatch.issues 0 = some issue := issueSeen
  have ledger : (due.native.drain.ledger due.fleet 0).phase = .active .a2 ∧
      (due.native.drain.ledger due.fleet 0).epoch = 0 := by
    unfold NativeDrain.State.ledger
    rw [control, issued]
    exact ⟨rfl, rfl⟩
  have owns : nativeDeciderOwns due.native.drain due.fleet key :=
    ⟨issue, issued, rfl, rfl, ledger.1, ledger.2⟩
  have authorized : Original.permitsSilentReplacement due key 3 := by
    left
    refine ⟨owns, ?_⟩
    change (due.native.drain.rows 0).effects (.start, 3) =
      some ⟨3, .start, .a2, (due.native.drain.ledger due.fleet 0).epoch⟩
    rw [ledger.2]
    exact stamp
  have enough : max prior.fleet.now 0 + ({} : NativeTiming.Limits).replace 0 ≤ due.fleet.now := by
    change max prior.fleet.now 0 + 1 ≤ prior.fleet.now + 1
    rw [Nat.max_zero]
    exact Nat.le_refl _
  have inherited : ¬ due.pendingInheritedWorkerNudge 30 := by
    rintro ⟨attempt, record, _, found, _⟩
    have empty : due.native.drain.workerCancellations attempt = none :=
      (congrArg (fun fields => fields.2.1.workerCancellations attempt) captures).trans rfl
    rw [empty] at found
    cases found
  exact ⟨livePauseTick _ _ nudgedFrame, .replaceSilent _ 30 3 ⟨key, since, since + 1⟩ {} prior.fleet.now
    ready debt unacted current ⟨authority, live⟩ hasNudge noWait (.inl ⟨0, reader, delivery, enough⟩) noRetained
    authorized inherited⟩

/-- After the real delivery and nudge, the obliged architect can be
replaced by the native due handler, with a real final tick. -/
theorem configuredOriginalChoiceReplacement (merge : OpaqueMerge.State) :
    ∃ before due after : RuleRunner.State,
      RuleRunner.Path Original (connectedAtPause merge) before ∧
      RuleRunner.Step Original before .daemon (.fleet .tick) due ∧
      RuleRunner.Step Original due .daemon (.replaceSilent 30 3) after ∧
      (world after).daemon.attempts 3 = some ⟨key, .architect, .ended⟩ := by
  obtain ⟨since, opened⟩ := opensReleaseChoice merge
  let s := readReleaseChoice merge since
  let t := steppedClock s (since + 1)
  let u := nudgedReleaseState t t.fleet.now
  obtain ⟨time, debt, unacted, fresh, live⟩ := choiceClockValues merge since (since + 1)
  have nudge := nudgeRelease (choiceClockFrame merge since (since + 1)) debt (Nat.le_of_eq time.symm) unacted fresh live
    (choiceNudgeWriter merge since (since + 1))
  have steps := replaceReleaseChoice merge since
  refine ⟨u, elapsed u, _, ?_, steps.1, steps.2, rfl⟩
  have delivered : RuleRunner.Path Original (connectedAtPause merge) (readReleaseChoice merge since) :=
    .next (.next .initial opened) (readsReleaseChoice merge since)
  -- Concatenate just the realized clock edges, retaining the canonical
  -- initial source sample of the obligation.
  have joined (n : Nat) : RuleRunner.Path Original (connectedAtPause merge) (steppedClock s n) := by
    induction n with
    | zero => exact delivered
    | succ n ih => exact .next ih (livePauseTick _ _ (choiceClockFrame merge since n))
  exact .next (joined _) nudge

#print axioms configuredOriginalChoiceReplacement

#print axioms undrainedInputs
#print axioms undrainedRunCausal

#print axioms undrainedRun
#print axioms undrainedRunFair

#print axioms undrainedPrefix

#print axioms configuredUndrainedStopSettlement

#print axioms repeatedReleaseFromBootRefutesProgress
#print axioms repeatedReleaseFromBootHasExactTrigger

#print axioms repeatedReleaseFromBootOperator
#print axioms repeatedReleaseFromBootKeepsExactTicket

#print axioms repeatedReleaseFromBoot
#print axioms repeatedReleaseBoots
#print axioms repeatedReleaseFromBootClock

#print axioms repeatedReleaseClockAndInputs

#print axioms configuredRepeatedReleaseRounds

#print axioms configuredUndrainedReleaseFork

-- The recurring operator changes only the release fields and clock of the
-- timed fleet. Invert competing handlers against this fixed view.
private def releaseData (f : TimedFleet.State) : TimedFleet.State :=
  { f with now := 0, releaseActor := none, fleet := { f.fleet with release := .ready 0 } }

private theorem repeatedData (merge : OpaqueMerge.State) (n : Nat) :
    releaseData ((repeatedRun merge).state n).fleet = releaseData (repaused merge).fleet := by
  have round (q : Nat) : releaseData (repeats merge q).fleet = releaseData (repaused merge).fleet := by
    induction q with
    | zero => rfl
    | succ q ih => exact ih
  apply everyRoundPhase merge n (P := fun s => releaseData s.fleet = releaseData (repaused merge).fleet)
  intro q phase below
  rcases (show phase = 0 ∨ phase = 1 ∨ phase = 2 ∨ phase = 3 ∨ phase = 4 by omega) with
    rfl | rfl | rfl | rfl | rfl <;> exact round q

private theorem repeatedConfigured (merge : OpaqueMerge.State) (n : Nat) :
    ((repeatedRun merge).state n).native.limits = some {} := by
  apply everyRoundPhase merge n (P := fun s => s.native.limits = some {})
  intro q phase below
  have frame := repeatsFrame merge q
  have later := elapsedFrame frame
  rcases (show phase = 0 ∨ phase = 1 ∨ phase = 2 ∨ phase = 3 ∨ phase = 4 by omega) with
    rfl | rfl | rfl | rfl | rfl
  · exact frame.limits
  · exact later.limits
  · exact later.limits
  · simpa [roundState, ended, queueNext, NativeState.recordReleaseEnd, later.active] using later.limits
  · simpa [roundState, gapAfter, ended, queueNext, capture, NativeState.captureFleet, NativeState.afterFleet,
      NativeState.recordReleaseEnd, setRelease, later.active] using later.limits

private def otherDaemonTimed (e : TimedFleet.Event) : Prop :=
  (DaemonHandler e ∧ (∀ ep, e ≠ .finishRelease ep)) ∨
    (match e with | .start .. | .base (.work (.enqueue ..)) => True | _ => False)

private def allDispatchTimed (e : TimedFleet.Event) : Prop :=
  DispatchHandler e ∨ (match e with | .base (.engine (.engine (.commitAsk _))) => True | _ => False)


private theorem repeatedSlots (merge : OpaqueMerge.State) (n : Nat) :
    (fleet ((repeatedRun merge).state n)).occupied = [CloseCleanup.reservation] :=
  congrArg (fun f => f.fleet.occupied) (repeatedData merge n)

private theorem repeatedGrantReplies (merge : OpaqueMerge.State) (n : Nat) :
    (fleet ((repeatedRun merge).state n)).grantReplies =
      put (fun _ => none) 3 (some (.committed ⟨0, 2⟩)) :=
  congrArg (fun f => f.fleet.grantReplies) (repeatedData merge n)

private theorem repeatedCurrent (merge : OpaqueMerge.State) (n : Nat) :
    (timed ((repeatedRun merge).state n)).current key :=
  ⟨issue, repeatedIssue merge n, rfl, .inl rfl⟩

private theorem vacantAt {α : Type} {row : Option α} {value : α}
    (absent : row = none) (found : row = some value) : False := by
  rw [absent] at found
  cases found

private theorem repeatedReservation {merge : OpaqueMerge.State} {n : Nat} {r : Admission.Reservation}
    (held : r ∈ (fleet ((repeatedRun merge).state n)).occupied) : r = CloseCleanup.reservation := by
  rw [repeatedSlots] at held
  exact List.mem_singleton.mp held

attribute [local simp] otherDaemonTimed allDispatchTimed DaemonHandler DispatchHandler

private theorem repeatedNoDaemonBase (merge : OpaqueMerge.State) (n : Nat) {action : Fleet.Action} {t}
    (move : Fleet.Step (fleet ((repeatedRun merge).state n)) .daemon action t)
    (guard : (timed ((repeatedRun merge).state n)).baseGuard action)
    (selected : otherDaemonTimed (.base action)) : False := by
  let s := (repeatedRun merge).state n
  have data := repeatedData merge n
  have sameWorld := repeatedWorld merge n
  cases action <;> try simp at selected
  case admission action =>
    cases action <;> try simp at selected
    case reserve =>
      cases move
      cases ‹Admission.Step _ _ _ _›
      have free : (fleet s).occupied.length < (fleet s).engine.capacity := by assumption
      have cap : (fleet s).engine.capacity = 1 := congrArg (fun f => f.fleet.engine.capacity) data
      change (fleet ((repeatedRun merge).state n)).occupied.length < (fleet s).engine.capacity at free
      rw [repeatedSlots, cap] at free
      exact (Nat.lt_irrefl 1) free
    case release =>
      cases move
      cases ‹Admission.Step _ _ _ _›
      expose_names
      change r ∈ (fleet ((repeatedRun merge).state n)).occupied at held
      obtain rfl := repeatedReservation held
      rcases reason with ⟨why, denied⟩ | ⟨x, found, stale⟩
      · change (fleet ((repeatedRun merge).state n)).grantReplies 3 = _ at denied
        rw [repeatedGrantReplies] at denied
        cases denied
      · change (world ((repeatedRun merge).state n)).dispatch.issues 0 = some x at found
        have exactRow := Option.some.inj ((repeatedIssue merge n).symm.trans found)
        subst x
        simp [issue, Issue.key, CloseCleanup.reservation, CloseCleanup.root] at stale
  case work action =>
    cases action <;> try simp at selected
    cases move
    cases ‹WorkStep _ _ _ _›
    cases ‹DispatchDuty› with
    | deliver id =>
      obtain ⟨report, _, found, _⟩ := ‹(DispatchDuty.deliver id).effect.ready _›
      exact vacantAt (congrArg (fun w => w.agents.reports id) sameWorld) found
    | commit obligation decision =>
      obtain ⟨_, _, _, _, _, _, found, _⟩ := ‹(DispatchDuty.commit obligation decision).effect.ready _›
      exact vacantAt (congrArg (fun w => w.agents.decisions obligation) sameWorld) found
  case engine action =>
    cases action <;> try simp at selected
    case enqueue =>
      cases move
      cases ‹V7.Step _ _ _ _›
      all_goals
        expose_names
        have known := ‹ParentDutyKey.current _ _›.1
        have absent : (world ((repeatedRun merge).state n)).dispatch.parents key.child.issue = none := by
          rw [sameWorld]
          change put (fun _ : IssueId => none) 0 none key.child.issue = none
          by_cases root : key.child.issue = 0 <;> simp [put, root]
        exact vacantAt absent known
    case engine event =>
      cases event <;> try simp at selected
      case wakePersonWait i =>
        obtain ⟨_, _, _, wait, _, _, _, _, _⟩ := guard
        exact vacantAt (congrArg (fun w => w.daemon.personWaits i) sameWorld) wait
      case nudgeArchitect =>
        cases move
        cases ‹V7.Step _ _ _ _›
        cases ‹Move _ _ _ _›
        expose_names
        have isPending := (repeatedAttempt merge n attemptId _ live).2
        cases congrArg Attempt.phase isPending

private theorem repeatedNoTimedDaemon (merge : OpaqueMerge.State) (n : Nat) {e t}
    (move : TimedFleet.Step ((repeatedRun merge).state n).fleet .daemon e t)
    (permitted : skipsDrain.permitsNativeFleet ((repeatedRun merge).state n) e t)
    (notSend : ∀ id, e ≠ .send id) (selected : otherDaemonTimed e) : False := by
  cases move
  case base => exact repeatedNoDaemonBase merge n (by assumption) (by assumption) selected
  case start =>
    expose_names
    cases move
    have slot : (fleet ((repeatedRun merge).state n)).hasAdmittedSlot key := (by assumption :
      (fleet ((repeatedRun merge).state n)).startsOpen ∧
      (fleet ((repeatedRun merge).state n)).hasAdmittedSlot key).2
    obtain ⟨r, held, same, _⟩ := slot
    obtain rfl := repeatedReservation held
    change EscalationKey.mk 0 0 = key at same
    subst key
    exact unique ⟨3, pending, (repeatedPending merge n).2.2.2, rfl, rfl, .inr rfl⟩
  case worker =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹V7.Step _ _ _ _›
    expose_names
    exact vacantAt (congrArg (fun w => w.dispatch.work key.issue request) (repeatedWorld merge n)) committed
  case send => exact notSend _ rfl
  case timeout =>
    expose_names
    simp only [Rules.permitsNativeFleet, repeatedConfigured] at permitted
    have empty : ((repeatedRun merge).state n).fleet.sent id = none :=
      congrArg (fun f => f.sent id) (repeatedData merge n)
    exact vacantAt empty permitted.2.1
  case retire =>
    expose_names
    have fixedTicket := (repeatedAttempt merge n id _ pending.2.2).2
    have sameKey : ticket.key = key := congrArg Attempt.key fixedTicket
    apply obsolete
    rw [sameKey]
    exact repeatedCurrent merge n
  case finishRelease =>
    exact selected.elim (fun h => h.2 _ rfl) id
  all_goals simp at selected

private theorem repeatedNoDispatchBase (merge : OpaqueMerge.State) (n : Nat) {action : Fleet.Action} {t}
    (move : Fleet.Step (fleet ((repeatedRun merge).state n)) .dispatch action t)
    (selected : allDispatchTimed (.base action)) : False := by
  have data := repeatedData merge n
  have sameWorld := repeatedWorld merge n
  cases action <;> try simp at selected
  case admission action =>
    cases action <;> try simp at selected
    cases move
    cases ‹Admission.Step _ _ _ _›
    expose_names
    change (fleet ((repeatedRun merge).state n)).grants id = some r at sent
    have grants : (fleet ((repeatedRun merge).state n)).grants =
        put (fun _ => none) 3 (some CloseCleanup.reservation) :=
      congrArg (fun f => f.fleet.grants) data
    rw [grants] at sent
    by_cases atGrant : id = 3
    · subst id
      change (fleet ((repeatedRun merge).state n)).grantReplies 3 = none at unanswered
      rw [repeatedGrantReplies] at unanswered
      cases unanswered
    · simp [put, atGrant] at sent
  case work action =>
    cases action <;> try simp at selected
    cases move
    cases ‹WorkStep _ _ _ _› <;> expose_names <;>
      exact vacantAt (congrArg (fun f => f.fleet.workRequests id) data) sent
  case terminal action =>
    cases action <;> try simp at selected
    case answer id =>
      cases move
      cases ‹TerminalStep _ _ _ _› <;>
        exact vacantAt (congrArg (fun f => f.fleet.finalRequests id) data) (by assumption)
  case engine action =>
    cases action <;> try simp at selected
    case engine event =>
      cases event <;> try simp at selected
      cases move
      cases ‹V7.Step _ _ _ _›
      cases ‹Move _ _ _ _›
      expose_names
      exact vacantAt (congrArg (fun w => w.agents.personAskIntents id) sameWorld) authored
    all_goals
      cases move
      cases ‹V7.Step _ _ _ _›
    case commitDuty =>
      expose_names
      exact vacantAt (congrArg (fun f => f.fleet.engine.pending key) data) sent
    case refuseStaleDuty =>
      expose_names
      exact vacantAt (congrArg (fun f => f.fleet.engine.pending key) data) sent
    case rearmDuty =>
      expose_names
      exact vacantAt (congrArg (fun f => f.fleet.engine.pending key) data) sent
    case commitParentChoice =>
      expose_names
      exact vacantAt (congrArg (fun f => f.fleet.engine.parentChoices key) data) sent
    case cancelParentChoice =>
      expose_names
      have empty : ((fleet ((repeatedRun merge).state n)).engine.owed key).isSome = false :=
        congrArg (fun f => (f.fleet.engine.owed key).isSome) data
      exact Bool.noConfusion (empty.symm.trans received)
    case commitParentEffect =>
      expose_names
      exact vacantAt (congrArg (fun f => f.fleet.engine.decisions key) data) decided
    case stopForChild =>
      expose_names
      exact vacantAt (congrArg (fun f => f.fleet.engine.parentChoices key) data) sent

private def repeatedNativeSelector (p : Part) (e : TimedFleet.Event) : Prop :=
  match p with
  | .daemon => otherDaemonTimed e ∧ (∀ id, e ≠ .send id)
  | .dispatch => allDispatchTimed e
  | _ => False

private theorem repeatedNoDirectTimed (merge : OpaqueMerge.State) (n : Nat) {p e t}
    (move : RuleRunner.Step skipsDrain ((repeatedRun merge).state n) p (.fleet e) t)
    (selected : repeatedNativeSelector p e) : False := by
  have native {p e f} (actual : TimedFleet.Step ((repeatedRun merge).state n).fleet p e f)
      (permitted : skipsDrain.permitsNativeFleet ((repeatedRun merge).state n) e f)
      (tag : repeatedNativeSelector p e) : False := by
    cases p
    case daemon => exact repeatedNoTimedDaemon merge n actual permitted tag.2 tag.1
    case dispatch =>
      cases actual
      exact repeatedNoDispatchBase merge n (by assumption) tag
    all_goals contradiction
  cases move
  case fleet actual =>
    cases actual <;> first | exact native (by assumption) (by assumption) selected | contradiction |
      simp [repeatedNativeSelector] at selected
  case admission actual =>
    cases actual <;> first | exact native (by assumption) (by assumption) selected | try contradiction
    case observed =>
      cases ‹AdmissionControls.DispatchObservation _ _ _› <;> simp [repeatedNativeSelector] at selected
  case parent actual =>
    cases actual <;> first | exact native (by assumption) (by assumption) selected | try contradiction
    case observed =>
      cases ‹AdmissionControls.DispatchObservation _ _ _› <;> simp [repeatedNativeSelector] at selected
  case dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem repeatedNoSelectedTimed (merge : OpaqueMerge.State) (n : Nat) {p label e t}
    (move : RuleRunner.Step skipsDrain ((repeatedRun merge).state n) p label t)
    (captures : timedEvent label = some e) (selected : repeatedNativeSelector p e) : False := by
  cases label <;> simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent,
    RuleRunner.EligibilityVerdict.event] at captures
  case fleet =>
    subst e
    exact repeatedNoDirectTimed merge n move selected
  case gap =>
    have off : ((repeatedRun merge).state n).gap = none :=
      congrArg (fun x => x.2.1) (roundTransport merge n)
    cases move <;> expose_names <;> rw [off] at tracked <;> cases tracked
  case eligibility =>
    subst e
    cases p <;> simp [repeatedNativeSelector] at selected
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> try contradiction
    all_goals
      simp at captures
      subst e
      cases p <;> simp [repeatedNativeSelector] at selected
  case duties =>
    cases ‹NativeDuties.Event› <;> try (cases ‹NativeDuties.Duty›) <;> try contradiction
    all_goals
      simp at captures <;> (subst e; cases p <;> simp [repeatedNativeSelector] at selected)
  all_goals
    subst e
    cases p <;> simp [repeatedNativeSelector] at selected

private theorem repeatedTimedFamily (merge : OpaqueMerge.State) {p selects}
    (matched : ∀ label, selects label → ∃ e, timedEvent label = some e ∧ repeatedNativeSelector p e) :
    Services (repeatedRun merge) p selects := by
  intro n recurs
  obtain ⟨m, _, label, t, chosen, move, _⟩ := recurs n (Nat.le_refl _)
  obtain ⟨e, captures, selected⟩ := matched label chosen
  have actual : RuleRunner.Step skipsDrain ((repeatedRun merge).state m) p label t := by
    simpa only [Runner.policy, repeatedRun, Nat.not_lt_zero, ite_false] using move
  exact (repeatedNoSelectedTimed merge m actual captures selected).elim

private theorem repeatedTimedDaemonServices (merge : OpaqueMerge.State) :
    (∀ e, DaemonHandler e → Services (repeatedRun merge) .daemon (fun label => timedEvent label = some e)) ∧
    (∀ k, Services (repeatedRun merge) .daemon (fun label => ∃ id, timedEvent label = some (.start k id))) ∧
    (∀ duty, Services (repeatedRun merge) .daemon
      (fun label => ∃ id, timedEvent label = some (.base (.work (.enqueue id duty))))) := by
  refine ⟨?_, ?_, ?_⟩
  · intro e handler
    by_cases finishes : ∃ ep, e = .finishRelease ep
    · obtain ⟨ep, rfl⟩ := finishes
      exact repeatedReleaseCompletesOneEpisode merge ep
    by_cases sends : ∃ id, e = .send id
    · obtain ⟨id, rfl⟩ := sends
      exact repeatedReleaseFencesSend merge id
    exact repeatedTimedFamily merge
      (fun _ seen => ⟨e, seen, Or.inl ⟨handler, fun ep h => finishes ⟨ep, h⟩⟩, fun id h => sends ⟨id, h⟩⟩)
  · intro k
    apply repeatedTimedFamily merge
    rintro _ ⟨id, seen⟩
    exact ⟨_, seen, .inr trivial, by intro _ h; cases h⟩
  · intro duty
    apply repeatedTimedFamily merge
    rintro _ ⟨id, seen⟩
    exact ⟨_, seen, .inr trivial, by intro _ h; cases h⟩

private theorem repeatedTimedDispatchServices (merge : OpaqueMerge.State) :
    (∀ e, DispatchHandler e → Services (repeatedRun merge) .dispatch (fun label => timedEvent label = some e)) ∧
    (∀ id, Services (repeatedRun merge) .dispatch
      (fun label => timedEvent label = some (.base (.engine (.engine (.commitAsk id)))))) :=
  ⟨fun e handler => repeatedTimedFamily merge (fun _ seen => ⟨e, seen, .inl handler⟩),
    fun _ => repeatedTimedFamily merge (fun _ seen => ⟨_, seen, .inr trivial⟩)⟩

private def repeatNativeView (s : RuleRunner.State) :=
  (s.native.workers, s.native.duties, s.native.finalization, s.native.drain.control,
    s.native.drain.workerCancellations)

private theorem repeatViewCapture {s : RuleRunner.State} {t : TimedFleet.State} {e : TimedFleet.Event}
    (release : e = .tick ∨ (∃ ep, e = .beginRelease ep) ∨ ∃ ep, e = .finishRelease ep) :
    repeatNativeView (capture s e t) = repeatNativeView s := by
  rcases release with rfl | ⟨_, rfl⟩ | ⟨_, rfl⟩ <;>
    cases configured : s.native.limits <;>
    simp [repeatNativeView, capture, NativeState.captureFleet, NativeState.afterFleet,
      NativeDuties.State.captureFleet, NativeDrain.State.afterFleet, NativeState.captureWorkerEnd, configured]

@[local simp] private theorem repeatViewTick (s : RuleRunner.State) :
    repeatNativeView (elapsed s) = repeatNativeView s :=
  repeatViewCapture (.inl rfl)

@[local simp] private theorem repeatViewQueue (s : RuleRunner.State) (ep : Nat) :
    repeatNativeView (queueNext s ep) = repeatNativeView s := rfl

@[local simp] private theorem repeatViewEnd (s : RuleRunner.State) (ep : Nat) :
    repeatNativeView (ended s ep) = repeatNativeView s := by
  by_cases active : s.fleet.fleet.release = .active ep <;>
    simp [repeatNativeView, ended, queueNext, NativeState.recordReleaseEnd, active]

@[local simp] private theorem repeatViewGap (s : RuleRunner.State) (ep : Nat) :
    repeatNativeView (gapAfter s ep) = repeatNativeView s :=
  (repeatViewCapture (.inr (.inr ⟨ep, rfl⟩))).trans (repeatViewEnd s ep)

@[local simp] private theorem repeatViewNextPause (s : RuleRunner.State) (ep : Nat) :
    repeatNativeView (nextPause s ep) = repeatNativeView s :=
  (repeatViewCapture (.inr (.inl ⟨ep + 1, rfl⟩))).trans (repeatViewGap s ep)

private theorem repeatNativeUnchanged (merge : OpaqueMerge.State) (n : Nat) :
    repeatNativeView ((repeatedRun merge).state n) = repeatNativeView (repaused merge) := by
  have round (q : Nat) : repeatNativeView (repeats merge q) = repeatNativeView (repaused merge) := by
    induction q with
    | zero => rfl
    | succ q ih =>
      change repeatNativeView (nextPause (elapsed (repeats merge q)) (2 + q)) = _
      rw [repeatViewNextPause, repeatViewTick]
      exact ih
  apply everyRoundPhase merge n (P := fun s => repeatNativeView s = repeatNativeView (repaused merge))
  intro q phase below
  refine Eq.trans ?_ (round q)
  rcases (show phase = 0 ∨ phase = 1 ∨ phase = 2 ∨ phase = 3 ∨ phase = 4 by omega) with
    rfl | rfl | rfl | rfl | rfl <;>
    simp only [roundState, repeatViewTick, repeatViewQueue, repeatViewEnd, repeatViewGap]

private theorem repeatedNoDrainRecovery (merge : OpaqueMerge.State) (n : Nat) (i : IssueId) :
    let s := (repeatedRun merge).state n
    let ledger := s.native.drain.ledger s.fleet i
    (¬ NativeDrain.InDrain s.native.drain s.fleet i) ∧ ledger.process ≠ .crashed := by
  have absent : ((repeatedRun merge).state n).native.drain.control i = none :=
    congrArg (fun view => view.2.2.2.1 i) (repeatNativeUnchanged merge n)
  have ground (row : Option Issue) :
      let c := (row.map fun x =>
        ({ phase := .active (NativeDrain.issueMode x), epoch := x.modeEpoch } : NativeDrain.Control)).getD {}
      (¬ ∃ old target, c.phase = .draining old target) ∧ c.process ≠ .crashed := by
    cases row <;> constructor
    all_goals first
    | (rintro ⟨_, _, no⟩; cases no)
    | (intro no; cases no)
  let s := (repeatedRun merge).state n
  have controls := ground ((world s).dispatch.issues i)
  unfold NativeDrain.InDrain
  dsimp only [NativeDrain.State.ledger]
  rw [absent]
  exact ⟨fun possible => controls.1 possible.2, controls.2⟩

private theorem repeatedNoScopedService (merge : OpaqueMerge.State) {p label}
    (deny : ∀ {m next}, RuleRunner.Step skipsDrain ((repeatedRun merge).state m) p label next → False) :
    Services (repeatedRun merge) p (· = label) := by
  intro first recurs
  obtain ⟨m, _, _, next, selected, move, _⟩ := recurs first (Nat.le_refl _)
  rw [selected] at move
  have actual : RuleRunner.Step skipsDrain ((repeatedRun merge).state m) p label next := by
    simpa only [Runner.policy, repeatedRun, Nat.not_lt_zero, ite_false] using move
  exact (deny actual).elim

private theorem repeatedNoGapService (merge : OpaqueMerge.State) (e : GapControls.Event) :
    Services (repeatedRun merge) .daemon (· = .gap e) := by
  apply repeatedNoScopedService merge
  intro n t move
  have off : ((repeatedRun merge).state n).gap = none :=
    congrArg (fun x => x.2.1) (roundTransport merge n)
  cases move <;> expose_names <;> rw [off] at tracked <;> cases tracked

private theorem repeatedNoRequestService (merge : OpaqueMerge.State) (e : RequestTransport.Event) :
    Services (repeatedRun merge) .daemon (· = .request e) := by
  apply repeatedNoScopedService merge
  intro n t move
  cases move
  expose_names
  have off : ((repeatedRun merge).state n).request = none :=
    congrArg Prod.fst (roundTransport merge n)
  rw [off] at tracked
  cases tracked

private theorem repeatedNoExpiryOther (merge : OpaqueMerge.State) (id : SessionId) :
    Services (repeatedRun merge) .daemon (· = .queueExpired id) := by
  by_cases saved : id = 3
  · subst id
    exact repeatedReleaseFencesExpiry merge
  apply repeatedNoScopedService merge
  intro n t move
  cases move
  expose_names
  exact saved (repeatedAttempt merge n id _ pending.2.2).1

private theorem repeatedNoWorkerService (merge : OpaqueMerge.State) (e : NativeWorker.Event) :
    Services (repeatedRun merge) .daemon (· = .workerClock e) := by
  apply repeatedNoScopedService merge
  intro n t move
  cases move
  cases ‹NativeWorker.Step _ _ _ _ _ .daemon _ _ _›
  all_goals
    have found : ∃ id k, (world ((repeatedRun merge).state n)).daemon.attempts id =
        some ⟨k, .worker, .running⟩ := ⟨_, _, by assumption⟩
    obtain ⟨id, k, found⟩ := found
    have different := (repeatedAttempt merge n id _ found).2
    cases congrArg Attempt.role different

private theorem repeatedNoCancelStart (merge : OpaqueMerge.State) (i : IssueId) (id : SessionId) :
    Services (repeatedRun merge) .daemon (· = .drain (.cancelStart i id)) := by
  apply repeatedNoScopedService merge
  intro n t move
  cases move
  cases ‹NativeDrain.Step _ _ .daemon (.cancelStart _ _) _ _›
  exact (repeatedNoDrainRecovery merge n i).1 (by assumption)

private theorem repeatedNoRecovery (merge : OpaqueMerge.State) (i : IssueId) :
    Services (repeatedRun merge) .dispatch (· = .drain (.boot i)) := by
  apply repeatedNoScopedService merge
  intro n t move
  cases move
  cases ‹NativeDrain.Step _ _ .dispatch (.boot _) _ _›
  exact (repeatedNoDrainRecovery merge n i).2 (by assumption)

private theorem repeatedNoAuthorizeStartCancel (merge : OpaqueMerge.State) (i : IssueId) (id : SessionId) :
    Services (repeatedRun merge) .dispatch (· = .drain (.authorizeStartCancellation i id)) := by
  apply repeatedNoScopedService merge
  intro n t move
  cases move
  cases ‹NativeDrain.Step _ _ .dispatch (.authorizeStartCancellation _ _) _ _›
  exact (repeatedNoDrainRecovery merge n i).1 (by assumption)

private theorem repeatedNoSendRetry (merge : OpaqueMerge.State) (req : RequestRef) :
    SenderService (repeatedRun merge) (SenderOwner req) (.retry req) := by
  intro first recurs
  obtain ⟨m, _, t, move, _⟩ := recurs first (Nat.le_refl _)
  have seen : settledGrantMail.expired req = some () := move.retryRequiresExpiration.2.2.2.1
  simp [settledGrantMail, GrantMailbox.received, put] at seen

private theorem repeatedNoChosenService (merge : OpaqueMerge.State) {p : Part} {selects}
    (deny : ∀ {m label next}, selects label →
      RuleRunner.Step skipsDrain ((repeatedRun merge).state m) p label next → False) :
    Services (repeatedRun merge) p selects := by
  intro first recurs
  obtain ⟨m, _, label, next, selectsLabel, move, _⟩ := recurs first (Nat.le_refl _)
  have actual : RuleRunner.Step skipsDrain ((repeatedRun merge).state m) p label next := by
    simpa only [Runner.policy, repeatedRun, Nat.not_lt_zero, ite_false] using move
  exact (deny selectsLabel actual).elim

private theorem repeatedNoSessionSource (merge : OpaqueMerge.State) (id seq : Nat) :
    Services (repeatedRun merge) .dispatch (fun e => ∃ owed, e = .duties (.session id seq owed)) := by
  apply repeatedNoChosenService merge
  intro n e t chosen move
  obtain ⟨owed, rfl⟩ := chosen
  cases move
  cases ‹NativeDuties.Step _ _ _ .dispatch (.session _ _ _) _ _ _›
  exact vacantAt (congrArg (fun view => view.2.1.failures id) (repeatNativeUnchanged merge n)) (by assumption)

private theorem repeatedNoWorkerSource (merge : OpaqueMerge.State) (id since : Nat) :
    Services (repeatedRun merge) .dispatch (fun e => ∃ owed, e = .workerDueSource (.commit id since owed)) := by
  apply repeatedNoChosenService merge
  intro n e t chosen move
  obtain ⟨owed, rfl⟩ := chosen
  cases move
  cases ‹WorkerDueSource.Step _ _ _ .dispatch _ _ _›
  exact vacantAt (congrArg (fun view => view.1.due (id, since)) (repeatNativeUnchanged merge n)) (by assumption)

private theorem repeatedNoFinalizedSource (merge : OpaqueMerge.State)
    (key : NativeFinalization.DeliveryKey) (result : NativeFinalization.Result) :
    Services (repeatedRun merge) .dispatch (fun e => ∃ owed, e = .duties (.finalized key result owed)) := by
  apply repeatedNoChosenService merge
  intro n e t chosen move
  obtain ⟨owed, rfl⟩ := chosen
  have absent : ((repeatedRun merge).state n).native.finalization.outcomes key = none :=
    congrArg (fun view => view.2.2.1.outcomes key) (repeatNativeUnchanged merge n)
  cases move <;> try contradiction
  all_goals
    cases ‹NativeDuties.Step _ _ _ .dispatch (.finalized _ _ _) _ _ _›
    cases ‹NativeFinalization.Step _ _ .dispatch (.record _ _) _ _›
    exact vacantAt absent (by assumption)

private theorem repeatedNoFinalizationPublish (merge : OpaqueMerge.State)
    (key : NativeFinalization.DeliveryKey) (result : NativeFinalization.Result) :
    Services (repeatedRun merge) .dispatch (· = .finalization (.publish key result)) := by
  apply repeatedNoScopedService merge
  intro n t move
  cases move
  cases ‹NativeFinalization.StepWith _ _ _ .dispatch _ _ _›
  exact vacantAt (congrArg (fun view => view.2.2.1.recorded key) (repeatNativeUnchanged merge n)) (by assumption)

private theorem captureKeepsSavedReady (s : NativeState) (f t : TimedFleet.State) (e : TimedFleet.Event) :
    (s.captureFleet f e t).savedReady = s.savedReady := by
  unfold NativeState.captureFleet
  split <;> rfl

private theorem endedKeepsSavedReady (s : RuleRunner.State) (episode : Nat) :
    (ended s episode).native.savedReady = s.native.savedReady := by
  by_cases active : s.fleet.fleet.release = .active episode <;>
    simp [ended, queueNext, NativeState.recordReleaseEnd, active]

private theorem gapKeepsSavedReady (s : RuleRunner.State) (episode : Nat) :
    (gapAfter s episode).native.savedReady = s.native.savedReady :=
  (captureKeepsSavedReady _ _ _ _).trans (endedKeepsSavedReady s episode)

private theorem repeatedSavedReady (merge : OpaqueMerge.State) (n : Nat) :
    ((repeatedRun merge).state n).native.savedReady = (fun _ => none) := by
  have tick (s : RuleRunner.State) : (elapsed s).native.savedReady = s.native.savedReady :=
    captureKeepsSavedReady _ _ _ _
  have round (q : Nat) : (repeats merge q).native.savedReady = (fun _ => none) := by
    induction q with
    | zero => rfl
    | succ q ih =>
      let s := repeats merge q
      change (nextPause (elapsed s) (2 + q)).native.savedReady = _
      unfold nextPause
      exact (captureKeepsSavedReady _ _ _ _).trans
        ((gapKeepsSavedReady _ _).trans ((tick s).trans ih))
  apply everyRoundPhase merge n (P := fun s => s.native.savedReady = (fun _ => none))
  intro q phase small
  have which : phase = 0 ∨ phase = 1 ∨ phase = 2 ∨ phase = 3 ∨ phase = 4 := by omega
  rcases which with rfl | rfl | rfl | rfl | rfl
  · exact round q
  · exact (tick _).trans (round q)
  · exact (tick _).trans (round q)
  · exact (endedKeepsSavedReady _ _).trans ((tick _).trans (round q))
  · exact (gapKeepsSavedReady _ _).trans ((tick _).trans (round q))

private theorem repeatedDetached (merge : OpaqueMerge.State) (n : Nat) :
    ((repeatedRun merge).state n).modeIssue = none := by
  apply everyRoundPhase merge n (P := fun s => s.modeIssue = none)
  intro q phase small
  have frame := repeatsFrame merge q
  have which : phase = 0 ∨ phase = 1 ∨ phase = 2 ∨ phase = 3 ∨ phase = 4 := by omega
  rcases which with rfl | rfl | rfl | rfl | rfl <;> exact frame.unattached

private theorem repeatedNoDecision (merge : OpaqueMerge.State) (n id : Nat) :
    (world ((repeatedRun merge).state n)).agents.decisions id = none :=
  congrArg (fun w => w.agents.decisions id) (repeatedWorld merge n)

private theorem repeatedSuffixTemporal (merge : OpaqueMerge.State) : Temporal (repeatedRun merge) := by
  obtain ⟨timedDaemon, start, enqueue⟩ := repeatedTimedDaemonServices merge
  obtain ⟨timedDispatch, ask⟩ := repeatedTimedDispatchServices merge
  obtain ⟨duty, choice, silent, retire⟩ := repeatedReleaseReaderAndRetirementServices merge
  have ready := ReleaseQuietServices.savedReady
    (r := repeatedRun merge) (fun n id => congrArg (fun table => table id) (repeatedSavedReady merge n))
  have carriedNudge := ReleaseQuietServices.carriedWorkerNudge (r := repeatedRun merge)
    (fun n id => congrArg (fun view => view.2.2.2.2 id) (repeatNativeUnchanged merge n))
  have quietDispatch := ReleaseQuietServices.dispatch (r := repeatedRun merge) (repeatedDetached merge 0)
    (repeatedDetached merge) (fun n id => congrArg (fun table => table id) (recurringDrainControl merge n))
    (repeatedNoDecision merge)
  refine ⟨?_, ?_, repeatedEnvoy merge, repeatedSuffixClock merge, repeatedOperator merge⟩
  · exact ⟨timedDaemon, start, fun id => repeatedNoGapService merge (.endObsolete id),
      fun id => repeatedNoRequestService merge (.retry id), repeatedNoSendRetry merge,
      repeatedNoExpiryOther merge, fun id since => repeatedNoWorkerService merge (.due id since),
      fun id => repeatedNoWorkerService merge (.exhaust id), silent,
      fun id => duty (.work id), fun id => duty (.refusal id), enqueue,
      fun key => duty (.parent key), repeatedNoCancelStart merge, retire, ready.1, ready.2, carriedNudge⟩
  · refine ⟨timedDispatch, ask, repeatedNoSessionSource merge, repeatedNoWorkerSource merge,
      repeatedNoFinalizedSource merge, repeatedNoFinalizationPublish merge, repeatedNoRecovery merge, ?_,
      choice, repeatedNoAuthorizeStartCancel merge, quietDispatch.1, quietDispatch.2.1, quietDispatch.2.2⟩
    intro issue attached
    have detached := repeatedDetached merge 0
    rw [detached] at attached
    cases attached

#print axioms repeatedSuffixTemporal

private def repeatBootPrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix skipsDrain 13 where
  state := releasePrefixState merge
  sender := releasePrefixSender
  owner := releasePrefixOwner
  event := releasePrefixEvent
  senderEvent := releasePrefixSenderEvent
  valid n before := by
    by_cases common : n < 12
    · exact sharedReleasePrefix merge n common skipsDrain (.inr rfl)
    have cut : n = 12 := by omega
    subst n
    exact (repeatedReleaseSharesBootPrefix merge).2.1

private theorem repeatBootCarry (merge : OpaqueMerge.State) : (repeatBootPrefix merge).ReleaseCarry := by
  intro n before ep active unended
  have inEpisode : n = 9 ∨ n = 10 ∨ n = 11 := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
    all_goals first | omega | cases active
  rcases inEpisode with rfl | rfl | rfl
  · have same : ep = 1 := (Fleet.Release.active.inj active).symm
    subst ep
    exact .inl ⟨10, by decide, by decide, rfl, rfl⟩
  · have same : ep = 1 := (Fleet.Release.active.inj active).symm
    subst ep
    exact .inl ⟨10, by decide, by decide, rfl, rfl⟩
  · have same : ep = 1 := (Fleet.Release.active.inj active).symm
    subst ep
    cases unended

theorem repeatedReleaseFromBootTemporal (merge : OpaqueMerge.State) : Temporal (repeatedReleaseFromBoot merge) :=
  (repeatBootPrefix merge).temporalJoin (repeatedRun merge) rfl rfl rfl
    (repeatBootCarry merge) (repeatedSuffixTemporal merge)

#print axioms repeatedReleaseFromBootTemporal

private def paddedPhase (j : Nat) : Nat :=
  if j = 0 then 0 else if j ≤ 10 then 1 else if j = 11 then 2 else if j = 12 then 3 else 4

private def phaseTaken : Nat → Nat
  | 0 => 0
  | 1 => 10
  | 2 => 11
  | 3 => 12
  | _ => 15

private def releaseSampleIndex (n : Nat) : Nat := 5 * (n / 16) + paddedPhase (n % 16)
private def releaseTakenIndex (n : Nat) : Nat := 16 * (n / 5) + phaseTaken (n % 5)

private theorem paddedDiv (n : Nat) : releaseSampleIndex n / 5 = n / 16 := by
  unfold releaseSampleIndex paddedPhase
  split <;> try omega
  split <;> try omega
  split <;> try omega
  split <;> omega

private theorem paddedMod (n : Nat) : releaseSampleIndex n % 5 = paddedPhase (n % 16) := by
  unfold releaseSampleIndex paddedPhase
  split <;> try omega
  split <;> try omega
  split <;> try omega
  split <;> omega

private theorem paddedAtTake (n : Nat) : releaseSampleIndex (releaseTakenIndex n) = n := by
  let q := n / 5
  let j := n % 5
  have phase := relevantPhase n
  have bound : phaseTaken j < 16 := by
    rcases phase with h | h | h | h | h <;> simp [j, h, phaseTaken]
  have same : paddedPhase (phaseTaken j) = j := by
    rcases phase with h | h | h | h | h <;> simp [j, h, phaseTaken, paddedPhase]
  change 5 * ((16 * q + phaseTaken j) / 16) + paddedPhase ((16 * q + phaseTaken j) % 16) = n
  have dv : (16 * q + phaseTaken j) / 16 = q := by omega
  have md : (16 * q + phaseTaken j) % 16 = phaseTaken j := by omega
  rw [dv, md, same]
  dsimp [q, j]
  omega

private theorem paddedAdvance (n : Nat) :
    releaseSampleIndex (n + 1) = releaseSampleIndex n + if n = releaseTakenIndex (releaseSampleIndex n) then 1 else 0 := by
  have splitPhase :
      n % 16 = 0 ∨ (0 < n % 16 ∧ n % 16 < 10) ∨ n % 16 = 10 ∨ n % 16 = 11 ∨ n % 16 = 12 ∨
      n % 16 = 13 ∨ n % 16 = 14 ∨ n % 16 = 15 := by omega
  have dv := paddedDiv n
  have md := paddedMod n
  unfold releaseTakenIndex
  rw [dv, md]
  have wrap : (n + 1) / 16 = n / 16 + (if n % 16 = 15 then 1 else 0) := by split <;> omega
  have next : (n + 1) % 16 = (n % 16 + 1) % 16 := by omega
  simp only [releaseSampleIndex, wrap, next]
  rcases splitPhase with h | h | h | h | h | h | h | h
  · simp [h, paddedPhase, phaseTaken] <;> omega
  · have advance : (n % 16 + 1) % 16 = n % 16 + 1 := by omega
    have nonzero : n % 16 ≠ 0 := by omega
    have within : n % 16 ≤ 10 := by omega
    have nextWithin : n % 16 + 1 ≤ 10 := by omega
    have noWrap : n % 16 ≠ 15 := by omega
    simp [advance, paddedPhase, phaseTaken, nonzero, within, nextWithin, noWrap] <;> omega
  all_goals simp [h, paddedPhase, phaseTaken] <;> first | omega | (split <;> omega)

private theorem repeatedQuietUnattached (merge : OpaqueMerge.State) (n : Nat) :
    ((repeatedRun merge).state n).native.pendingInput = none ∧ ((repeatedRun merge).state n).modeIssue = none := by
  apply everyRoundPhase merge n (P := fun s => s.native.pendingInput = none ∧ s.modeIssue = none)
  intro q phase below
  have frame := repeatsFrame merge q
  have later := elapsedFrame frame
  rcases (show phase = 0 ∨ phase = 1 ∨ phase = 2 ∨ phase = 3 ∨ phase = 4 by omega) with
    rfl | rfl | rfl | rfl | rfl
  · exact ⟨frame.unbuffered, frame.unattached⟩
  · exact ⟨later.unbuffered, later.unattached⟩
  · exact ⟨later.unbuffered, later.unattached⟩
  · simp [roundState, ended, queueNext, NativeState.recordReleaseEnd, later.active, later.unbuffered, later.unattached]
  · simp [roundState, gapAfter, ended, queueNext, capture, NativeState.captureFleet, NativeState.afterFleet,
      NativeState.recordReleaseEnd, setRelease, later.active, later.unbuffered, later.unattached]

private noncomputable def paddedRepeatedRun (merge : OpaqueMerge.State) : Runner skipsDrain where
  state n := (repeatedRun merge).state (releaseSampleIndex n)
  event n := if n = releaseTakenIndex (releaseSampleIndex n) then (repeatedRun merge).event (releaseSampleIndex n)
    else .fleet releaseSample
  owner _ := .daemon
  sender _ := settledGrantMail
  senderEvent _ := none
  valid n := by
    have advance := paddedAdvance n
    simp only [Nat.not_lt_zero, ite_false]
    split
    · rename_i selected
      rw [ite_eq_left selected] at advance
      rw [advance]
      simpa only [repeatedRun, Nat.not_lt_zero, ite_false] using (repeatedRun merge).valid (releaseSampleIndex n)
    · rename_i waiting
      rw [ite_eq_right waiting, Nat.add_zero] at advance
      rw [advance]
      let k := releaseSampleIndex n
      have safe := repeatedQuietUnattached merge k
      have ungapped : ((repeatedRun merge).state k).gap = none :=
        congrArg (fun x => x.2.1) (roundTransport merge k)
      exact localEdge (releaseSampleStep rfl ungapped safe.2 safe.1) safe.1

private theorem paddedLast (n : Nat) : n ≤ releaseTakenIndex (releaseSampleIndex n) := by
  unfold releaseTakenIndex
  rw [paddedDiv, paddedMod]
  unfold paddedPhase
  split <;> try (simp only [phaseTaken]; omega)
  split <;> try (simp only [phaseTaken]; omega)
  split <;> try (simp only [phaseTaken]; omega)
  split <;> (simp only [phaseTaken]; omega)

private def mutantSampling (merge : OpaqueMerge.State) :
    ReleaseSampling.Padding (repeatedRun merge) (paddedRepeatedRun merge) where
  sample := releaseSampleIndex
  takeAt := releaseTakenIndex
  first := rfl
  order i j later := by
    induction j with
    | zero =>
      have same : i = 0 := by omega
      subst i
      exact Nat.le_refl _
    | succ j ih =>
      by_cases equal : i = j + 1
      · rw [equal]
        exact Nat.le_refl _
      · exact Nat.le_trans (ih (by omega)) (by rw [paddedAdvance]; omega)
  last := paddedLast
  atTake := paddedAtTake
  state _ := rfl
  sender _ := rfl
  policy n := by simp only [Runner.policy, paddedRepeatedRun, repeatedRun, Nat.not_lt_zero, ite_false]
  owner _ := rfl
  event n := by simp only [paddedRepeatedRun, paddedAtTake, ite_true]
  wire _ := rfl

private theorem paddedRepeatedTemporal (merge : OpaqueMerge.State) : Temporal (paddedRepeatedRun merge) :=
  (mutantSampling merge).temporal (repeatedSuffixTemporal merge)

#print axioms paddedRepeatedTemporal

private def choiceReplacementCut (merge : OpaqueMerge.State) (since : Nat) : RuleRunner.State :=
  let prior := steppedClock (readReleaseChoice merge since) (since + 1)
  replacedReleaseChoice (elapsed (nudgedReleaseState prior prior.fleet.now))

private theorem passiveDrain {s : RuleRunner.State} {e : TimedFleet.Event} {t : TimedFleet.State}
    (passive : e = .tick ∨ (∃ id, e = .base (.engine (.engine (.nudgeArchitect id)))) ∨
      (∃ ep, e = .finishRelease ep) ∨ ∃ ep, e = .beginRelease ep) :
    (capture s e t).native.drain = s.native.drain := by
  have noQueue (i : IssueId) (a : NativeDrain.Addr) :
      NativeDrain.captureQueue s.native.drain s.fleet t e i a = none := by
    obtain ⟨kind, id⟩ := a
    rcases passive with rfl | ⟨_, rfl⟩ | ⟨_, rfl⟩ | ⟨_, rfl⟩ <;> cases kind <;> rfl
  have noCommit (i : IssueId) (a : NativeDrain.Addr) :
      NativeDrain.captureCommit s.fleet t e i a = false := by
    obtain ⟨kind, id⟩ := a
    rcases passive with rfl | ⟨_, rfl⟩ | ⟨_, rfl⟩ | ⟨_, rfl⟩ <;> cases kind <;> rfl
  change (if s.native.limits.isSome then s.native.drain.afterFleet s.fleet e t else s.native.drain) = _
  split
  · exact NativeDrain.afterFleetUnchanged (fun i a => ⟨noQueue i a, noCommit i a⟩)
  · rfl

private theorem steppedClockDrain (s : RuleRunner.State) (n : Nat) :
    (steppedClock s n).native.drain = s.native.drain := by
  induction n with
  | zero => rfl
  | succ n ih =>
    change (elapsed (steppedClock s n)).native.drain = s.native.drain
    exact (passiveDrain (.inl rfl)).trans ih

private theorem gapKeepsDrain (s : RuleRunner.State) (ep : Nat) (active : (fleet s).release = .active ep) :
    (gapAfter s ep).native.drain = s.native.drain := by
  have native : (ended s ep).native.drain = s.native.drain := by
    simp [ended, queueNext, NativeState.recordReleaseEnd, active]
  exact (passiveDrain (.inr (.inr (.inl ⟨ep, rfl⟩)))).trans native

private theorem choiceReplacementFacts (merge : OpaqueMerge.State) (since : Nat) :
    let s := choiceReplacementCut merge since
    (fleet s).release = .active 2 ∧ (timed s).releaseActor = some actor ∧
    s.native.limits = some {} ∧ s.modeIssue = none ∧ s.gap = none ∧
    s.native.pendingInput = none ∧ s.native.pendingRelease = none ∧
    s.native.drain = (readReleaseChoice merge since).native.drain := by
  let p := steppedClock (readReleaseChoice merge since) (since + 1)
  have frame := choiceClockFrame merge since (since + 1)
  have bound : (choiceReplacementCut merge since).native.pendingRelease = none := by
    have noQueue : p.native.pendingRelease = none := frame.noQueue
    have afterNudge : (nudgedReleaseState p p.fleet.now).native.pendingRelease = none := by
      change (p.native.pendingRelease.bind _) = none
      rw [noQueue]
      rfl
    change ((nudgedReleaseState p p.fleet.now).native.pendingRelease.bind _) = none
    rw [afterNudge]
    rfl
  refine ⟨frame.active, frame.owner, frame.limits, frame.unattached, frame.ungapped, frame.quiet, bound, ?_⟩
  change (elapsed (nudgedReleaseState p p.fleet.now)).native.drain = (readReleaseChoice merge since).native.drain
  calc
    _ = (nudgedReleaseState p p.fleet.now).native.drain := passiveDrain (.inl rfl)
    _ = p.native.drain := passiveDrain (.inr (.inl ⟨30, rfl⟩))
    _ = _ := steppedClockDrain _ _

private def firstRetryGap (merge : OpaqueMerge.State) (since : Nat) : RuleRunner.State :=
  gapAfter (elapsed (choiceReplacementCut merge since)) 2

private theorem firstRetryGapEdges (merge : OpaqueMerge.State) (since : Nat) :
    let s := choiceReplacementCut merge since
    RuleRunner.Step Original s .daemon (.fleet .tick) (elapsed s) ∧
    RuleRunner.Step Original (elapsed s) .daemon (.queueRelease 3 actor) (queueNext (elapsed s) 2) ∧
    RuleRunner.Step Original (queueNext (elapsed s) 2) .daemon (.releaseEndInput 2) (ended (elapsed s) 2) ∧
    RuleRunner.Step Original (ended (elapsed s) 2) .daemon (.fleet (.finishRelease 2)) (firstRetryGap merge since) := by
  let s := choiceReplacementCut merge since
  obtain ⟨active, owner, configured, detached, ungapped, quiet, queue, _⟩ := choiceReplacementFacts merge since
  have stillEmpty : (elapsed s).native.pendingRelease = none := by
    change (s.native.pendingRelease.bind _) = none
    rw [queue]
    rfl
  exact ⟨originalReleaseTick s configured detached ungapped quiet,
    .queueRelease _ 2 3 actor active (by decide) stillEmpty,
    .releaseEndInput _ 2,
    originalReleaseConcludes (elapsed s) 2 active owner configured detached ungapped quiet⟩

#print axioms firstRetryGapEdges

private theorem steppedReleaseData (s : RuleRunner.State) (n : Nat) :
    releaseData (steppedClock s n).fleet = releaseData s.fleet := by
  induction n with
  | zero => rfl
  | succ _ ih => exact ih

private theorem firstOriginalRetryCut (merge : OpaqueMerge.State) (since : Nat) :
    let t := firstRetryGap merge since
    ReleaseRetry.RetryCut t key 4 issue ∧
      (∀ id clock, ¬ t.fleet.pending id clock) ∧
      (∀ k, (fleet t).admission.wanted k → k = key) ∧
      (∀ i request, (world t).dispatch.work i request = none) := by
  let p := steppedClock (readReleaseChoice merge since) (since + 1)
  let due := elapsed (nudgedReleaseState p p.fleet.now)
  let s := choiceReplacementCut merge since
  let t := firstRetryGap merge since
  obtain ⟨active, _, scheduled, attached, ungapped, quiet, _, drain⟩ := choiceReplacementFacts merge since
  have snapshot := steppedReleaseData (readReleaseChoice merge since) (since + 1)
  have noDrift : t.native.drain = (readReleaseChoice merge since).native.drain :=
    (gapKeepsDrain (elapsed s) 2 active).trans ((passiveDrain (.inl rfl)).trans drain)
  have hasIssue : (world t).dispatch.issues 0 = some issue :=
    congrArg (fun f => f.fleet.engine.world.dispatch.issues 0) snapshot
  have oldAttempts : (world p).daemon.attempts =
      put (put (fun _ => none) 3 (some pending)) 3 (some CloseCleanup.architect) :=
    congrArg (fun f => f.fleet.engine.world.daemon.attempts) snapshot
  have endedAttempts : (world t).daemon.attempts =
      put (fun _ => none) 3 (some ⟨key, .architect, .ended⟩) := by
    change put (world p).daemon.attempts 3 (some ⟨key, .architect, .ended⟩) = _
    rw [oldAttempts]
    funext id
    by_cases isOld : id = 3 <;> simp [put, isOld]
  have hasSlot : (fleet t).occupied = [CloseCleanup.reservation] :=
    congrArg (fun f => f.fleet.occupied) snapshot
  have gaveSlot : (fleet t).grantReplies 3 = some (.committed ⟨0, 2⟩) :=
    congrArg (fun f => f.fleet.grantReplies 3) snapshot
  have awake : ((fleet t).engine.retries key |>.getD {}).nextAt ≤ t.fleet.now := by
    have cap : due.fleet.backoffCap = 1 := congrArg TimedFleet.State.backoffCap snapshot
    let r := ((fleet due).engine.retries key).getD {}
    change ((put (fleet due).engine.retries key (some (r.failed due.fleet.now due.fleet.backoffCap)) key).getD {}).nextAt ≤
      due.fleet.now + 1
    simp only [put, Retry.failed, cap]
    exact Nat.add_le_add_left (Nat.min_le_left _ _) _
  have cfg : t.native.limits = some {} := by
    change (gapAfter (elapsed s) 2).native.limits = some {}
    have kept : (elapsed s).native.limits = some {} := scheduled
    have running : (fleet (elapsed s)).release = .active 2 := active
    simp [gapAfter, ended, queueNext, capture, NativeState.captureFleet, NativeState.afterFleet,
      NativeState.recordReleaseEnd, setRelease, kept, running]
  have clear : t.native.pendingInput = none := by
    change (gapAfter (elapsed s) 2).native.pendingInput = none
    have kept : (elapsed s).native.pendingInput = none := quiet
    have running : (fleet (elapsed s)).release = .active 2 := active
    simp [gapAfter, ended, queueNext, capture, NativeState.captureFleet, NativeState.afterFleet,
      NativeState.recordReleaseEnd, setRelease, running, kept]
  refine ⟨{
    configured := cfg
    quiet := clear
    ungapped := ungapped
    unattached := attached
    queuePermit := trivial
    openRelease := ⟨2, rfl⟩
    slot := ⟨CloseCleanup.reservation, by rw [hasSlot]; exact List.mem_cons_self .., rfl, .inr ⟨_, gaveSlot⟩⟩
    listedSlot := ?_
    issue := hasIssue
    current := rfl
    active := .inl rfl
    unborn := by rw [endedAttempts]; rfl
    noPriorTicket := congrArg (fun f => f.starts 4) snapshot
    unanswered := congrArg (fun f => f.results 4) snapshot
    noPriorEffect := by rw [noDrift]; rfl
    modeGuard := Rules.permitsEpochZero _ _ _ rfl
    decider := ?_
    idFresh := by
      intro i request work found
      have absent : (world t).dispatch.work i request = none :=
        congrArg (fun f => f.fleet.engine.world.dispatch.work i request) snapshot
      exact (vacantAt absent found).elim
    openMode := ?_
    notWorking := ?_
    notWaiting := ?_
    due := awake }, ?_, ?_, ?_⟩
  · have listed : (world t).daemon.slots = [0] :=
      congrArg (fun f => f.fleet.engine.world.daemon.slots) snapshot
    change 0 ∈ (world t).daemon.slots
    rw [listed]
    exact List.mem_cons_self ..
  · have known : (NativeDrain.world t.fleet).dispatch.issues 0 = some issue := hasIssue
    have metadata : (t.native.drain.ledger t.fleet 0).phase = .active .a2 ∧
        (t.native.drain.ledger t.fleet 0).epoch = 0 := by
      have blank : t.native.drain.control 0 = none := by rw [noDrift]; rfl
      unfold NativeDrain.State.ledger
      rw [blank, known]
      exact ⟨rfl, rfl⟩
    exact ⟨issue, known, rfl, rfl, metadata.1, metadata.2⟩
  · unfold NativeDrain.Ledger.activeAt NativeDrain.State.ledger
    rw [noDrift]
    change let c := (((world t).dispatch.issues 0).map fun x =>
          ({ phase := .active (NativeDrain.issueMode x), epoch := x.modeEpoch } : NativeDrain.Control)).getD {}
      c.process ≠ .crashed ∧ c.phase = .active .a2 ∧ c.epoch = 0 ∧ issue.modeEpoch = 0 ∧
        NativeDrain.issueMode issue = .a2
    rw [hasIssue]
    exact ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
  · rintro ⟨id, attempt, found, _, _, live⟩
    rw [endedAttempts] at found
    by_cases old : id = 3
    · subst id
      have phase : AttemptPhase.ended = attempt.phase := congrArg Attempt.phase (Option.some.inj found)
      rcases live with running | pending
      · cases phase.trans running
      · cases phase.trans pending
    · simp [put, old] at found
  · rintro ⟨id, _, found, _⟩
    have absent : (world t).daemon.personWaits 0 = none :=
      congrArg (fun f => f.fleet.engine.world.daemon.personWaits 0) snapshot
    exact vacantAt absent found
  · intro id clock pending
    have found := pending.2.2
    change (world t).daemon.attempts id = some ⟨clock.key, clock.role, .pending⟩ at found
    rw [endedAttempts] at found
    by_cases old : id = 3
    · subst id
      cases congrArg Attempt.phase (Option.some.inj found)
    · simp [put, old] at found
  · intro k wanted
    obtain ⟨_, res, held, atKey, _⟩ := wanted
    change res ∈ (fleet t).occupied at held
    rw [hasSlot] at held
    obtain rfl := List.mem_singleton.mp held
    exact atKey.symm
  · intro i request
    exact congrArg (fun f => f.fleet.engine.world.dispatch.work i request) snapshot

private theorem firstRetryEdges (merge : OpaqueMerge.State) (since : Nat) :
    let t := firstRetryGap merge since
    let intent := ReleaseRetry.allocated t key 4
    RuleRunner.Step Original t .daemon (.fleet (.start key 4)) intent ∧
      RuleRunner.Step Original intent .daemon (.fleet (.send 4)) (ReleaseRetry.transmitted intent key 4) := by
  let s := choiceReplacementCut merge since
  obtain ⟨active, _, _, _, _, _, _, drain⟩ := choiceReplacementFacts merge since
  have same : (firstRetryGap merge since).native.drain = (readReleaseChoice merge since).native.drain :=
    (gapKeepsDrain (elapsed s) 2 active).trans ((passiveDrain (.inl rfl)).trans drain)
  exact ReleaseRetry.retryThenSend (firstOriginalRetryCut merge since).1 rfl rfl rfl rfl
    (by rw [same]; rfl) (by rw [same]; rfl) (by rw [same]; rfl)

/-- Once the first reader is replaced, its old slot authorizes a genuinely
fresh retry in the next release gap. It uses no outside stop command. -/
theorem configuredOriginalFirstRetry (merge : OpaqueMerge.State) :
    ∃ since, let t := firstRetryGap merge since
      let intent := ReleaseRetry.allocated t key 4
      RuleRunner.Step Original (connectedAtPause merge) .dispatch (.openChoice key 30)
        (openReleaseChoice merge since) ∧
      RuleRunner.Step Original t .daemon (.fleet (.start key 4)) intent ∧
      RuleRunner.Step Original intent .daemon (.fleet (.send 4)) (ReleaseRetry.transmitted intent key 4) := by
  obtain ⟨since, opened⟩ := opensReleaseChoice merge
  exact ⟨since, opened, firstRetryEdges merge since⟩

#print axioms configuredOriginalFirstRetry

private def firstRetrySent (merge : OpaqueMerge.State) (since : Nat) : RuleRunner.State :=
  ReleaseRetry.transmitted (ReleaseRetry.allocated (firstRetryGap merge since) key 4) key 4

private def originalBeginsQueued (s : RuleRunner.State) (ep : Nat) : RuleRunner.State :=
  capture s (.beginRelease ep) (setRelease s.fleet (.active ep) (some actor))

private theorem readyToQueuedRelease {s : RuleRunner.State} {last ep : Nat}
    (configured : s.native.limits = some {}) (detached : s.modeIssue = none)
    (ungapped : s.gap = none) (quiet : s.native.pendingInput = none)
    (ready : (fleet s).release = .ready last) (queued : s.native.pendingRelease = some (ep, actor))
    (newer : last < ep) (drained : s.fleet.canPauseForRelease) :
    RuleRunner.Step Original s .daemon (.fleet (.beginRelease ep)) (originalBeginsQueued s ep) := by
  refine .fleet _ (.native (.beginRelease _ _ actor _ drained (.releaseBegan _ _ _ ready newer)))
    (by intro i missing; rw [detached] at missing; cases missing) ungapped trivial (.inl rfl) ?_ ?_
  · simp only [Rules.permitsNativeFleet, configured]
    exact ⟨by simp [Rules.allowsNormal, quiet], .inr ⟨actor, queued, rfl⟩⟩
  · rw [Rules.permitsDrainFleet, configured]
    exact releaseFrame (.inl ⟨ep, rfl⟩) rfl

private theorem firstRetryQueued (merge : OpaqueMerge.State) (since : Nat) :
    (firstRetrySent merge since).native.pendingRelease = some (3, actor) := by
  apply ReleaseRetry.transmittedKeepsQueued (last := 2) rfl
  have active : (fleet (elapsed (choiceReplacementCut merge since))).release = .active 2 :=
    (choiceReplacementFacts merge since).1
  change (gapAfter (elapsed (choiceReplacementCut merge since)) 2).native.pendingRelease = some (3, actor)
  simp [gapAfter, ended, queueNext, capture, NativeState.captureFleet, NativeState.afterFleet,
    NativeState.recordReleaseEnd, setRelease, active]

private theorem firstRetryLetsReleaseBegin (merge : OpaqueMerge.State) (since : Nat) :
    let sent := firstRetrySent merge since
    RuleRunner.Step Original sent .daemon (.fleet (.beginRelease 3)) (originalBeginsQueued sent 3) := by
  obtain ⟨cut, settled, one, noWork⟩ := firstOriginalRetryCut merge since
  have queued := firstRetryQueued merge since
  exact readyToQueuedRelease cut.configured cut.unattached cut.ungapped cut.quiet rfl queued (by decide)
    (ReleaseRetry.canReenterAfterSend settled one noWork)

#print axioms firstRetryLetsReleaseBegin

private def repeatedCommands (n : Nat) : Option Input :=
  match n with
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility grantLaunchVerdict)
  | 6 => some (.senderAccepted (.grant 3))
  | 8 => some (.releaseBegin 1)
  | 9 => some (.releaseQueued 2 actor)
  | 10 => some (.releaseEnd 1)
  | 14 => some (.ready 3)
  | 17 => some (.dutyTaken (.work 30) 3)
  | n => if n < 13 then none else
      match (n - 13) % 16 with
      | 10 => some (.releaseQueued (3 + (n - 13) / 16) actor)
      | 11 => some (.releaseEnd (2 + (n - 13) / 16))
      | _ => none

private def repeatTakes (original : Bool) (n : Nat) : Bool :=
  original || (decide (n ≠ 14) && decide (n ≠ 17))

private def repeatedInputs (original : Bool) : InputTrace :=
  FairContinuation.sampleScript repeatedCommands (repeatTakes original) {}

private theorem repeatTakesMandatory (original : Bool) (n : Nat) (entry : Input)
    (scripted : repeatedCommands n = some entry) (required : ¬ ResponseInput entry) :
    repeatTakes original n = true := by
  by_cases ready : n = 14
  · subst n
    have response : ResponseInput entry := by
      have same : Input.ready 3 = entry := Option.some.inj scripted
      subst entry
      trivial
    exact (required response).elim
  by_cases read : n = 17
  · subst n
    have response : ResponseInput entry := by
      have same : Input.dutyTaken (.work 30) 3 = entry := Option.some.inj scripted
      subst entry
      trivial
    exact (required response).elim
  simp [repeatTakes, ready, read]

private theorem repeatedMatches : MatchedArrivals (repeatedInputs true) (repeatedInputs false) 11 true := by
  apply FairContinuation.sampleScriptMatches
  · intro n before
    have notReady : n ≠ 14 := by omega
    have notRead : n ≠ 17 := by omega
    simp [repeatTakes, notReady, notRead]
  · intro n entry scripted required
    rw [repeatTakesMandatory true n entry scripted required, repeatTakesMandatory false n entry scripted required]

#print axioms repeatedMatches

private theorem noChoiceWithoutReader {choice : NativeChoice.State} {before after : TimedFleet.State}
    {k : EscalationKey} {since : Nat} (old : ¬ choice.candidate k since)
    (noReader : ¬ NativeChoice.ready after k) : ¬ (choice.capture before after).candidate k since := by
  rintro (⟨older, _⟩ | ⟨ready, _⟩)
  · exact old older
  · exact noReader ready

private theorem grantBeforeReader (merge : OpaqueMerge.State) (n : Nat) (pre : n < 5) :
    ¬ NativeChoice.ready (grantLaunchState merge n).fleet key := by
  rintro ⟨_, id, _, found⟩
  rcases n with _ | _ | _ | _ | _ | n
  all_goals first | omega | cases found

private theorem grantBeforeChoice (merge : OpaqueMerge.State) (n since : Nat) (pre : n ≤ 5) :
    ¬ (grantLaunchState merge n).native.choice.candidate key since := by
  induction n with
  | zero => exact id
  | succ n ih =>
    have earlier := ih (by omega)
    have kind : n = 0 ∨ n = 1 ∨ n = 2 ∨ n = 3 ∨ n = 4 := by omega
    rcases kind with rfl | rfl | rfl | rfl | rfl
    · exact noChoiceWithoutReader earlier (grantBeforeReader merge 1 (by decide))
    · exact noChoiceWithoutReader earlier (grantBeforeReader merge 2 (by decide))
    · exact noChoiceWithoutReader earlier (grantBeforeReader merge 3 (by decide))
    · exact noChoiceWithoutReader earlier (grantBeforeReader merge 4 (by decide))
    · exact earlier

private theorem firstReleaseOpensChoiceAtZero (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (connectedAtPause merge) .dispatch (.openChoice key 30) (openReleaseChoice merge 0) := by
  let s := connectedAtPause merge
  have ready : NativeChoice.ready s.fleet key := ⟨liveIdleScope merge, 3, rfl, rfl⟩
  have old (since : Nat) : ¬ (readyAtPause merge).native.choice.candidate key since :=
    grantBeforeChoice merge 5 since (by decide)
  have event : s.native.choice.candidate key 0 := .inr ⟨ready, notReadyAtPause merge, old, rfl⟩
  have configured : s.native.limits = some ({} : NativeTiming.Limits) := rfl
  have fresh : NativeDuties.FreshOwed s.native.duties s.fleet 30 := ⟨rfl, rfl⟩
  have undecided : (world s).dispatch.decided 30 = none := rfl
  exact .openChoice s key 30 0 {} configured event ready.1 fresh undecided

#print axioms firstReleaseOpensChoiceAtZero

private def originalReleasePrefixState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  let read := readReleaseChoice merge 0
  let due := steppedClock read 1
  let nudged := nudgedReleaseState due due.fleet.now
  let replaced := choiceReplacementCut merge 0
  if n ≤ 12 then releasePrefixState merge n else
    match n with
    | 13 => sent merge
    | 14 => drainedPause merge
    | 15 => readyAtPause merge
    | 16 => connectedAtPause merge
    | 17 => openReleaseChoice merge 0
    | 18 => read
    | 19 => due
    | 20 => nudged
    | 21 => elapsed nudged
    | 22 => replaced
    | 23 => elapsed replaced
    | 24 => queueNext (elapsed replaced) 2
    | 25 => ended (elapsed replaced) 2
    | 26 => firstRetryGap merge 0
    | 27 => ReleaseRetry.allocated (firstRetryGap merge 0) key 4
    | 28 => firstRetrySent merge 0
    | _ => originalBeginsQueued (firstRetrySent merge 0) 3

private def originalReleasePrefixEvent (n : Nat) : RuleRunner.Event :=
  if n < 12 then releasePrefixEvent n else
    match n with
    | 12 => .fleet (.send 3)
    | 13 => .fleet (.beginRelease 2)
    | 14 => .ingress (.ready 3)
    | 15 => .acceptReady 3
    | 16 => .openChoice key 30
    | 17 => .dutyInput (.work 30) 3
    | 18 | 20 | 22 => .fleet .tick
    | 19 => .fleet (.base (.engine (.engine (.nudgeArchitect 30))))
    | 21 => .replaceSilent 30 3
    | 23 => .queueRelease 3 actor
    | 24 => .releaseEndInput 2
    | 25 => .fleet (.finishRelease 2)
    | 26 => .fleet (.start key 4)
    | 27 => .fleet (.send 4)
    | _ => .fleet (.beginRelease 3)

private def originalReleasePrefixOwner (n : Nat) : Part :=
  if n = 16 then .dispatch else releasePrefixOwner n

private abbrev OriginalPrefixEdge (merge : OpaqueMerge.State) (n : Nat) : Prop :=
  ComposedStep Original (originalReleasePrefixState merge n) (releasePrefixSender n)
    (originalReleasePrefixOwner n) (originalReleasePrefixEvent n) (releasePrefixSenderEvent n)
    (originalReleasePrefixState merge (n + 1)) (releasePrefixSender (n + 1))

private theorem originalPrefixAllocate (merge : OpaqueMerge.State) : OriginalPrefixEdge merge 26 := by
  let t := firstRetryGap merge 0
  let allocated := ReleaseRetry.allocated t key 4
  change ComposedStep Original t settledGrantMail .daemon (.fleet (.start key 4)) none allocated settledGrantMail
  exact localEdge (firstRetryEdges merge 0).1 (firstOriginalRetryCut merge 0).1.quiet

private theorem originalPrefixSendRetry (merge : OpaqueMerge.State) : OriginalPrefixEdge merge 27 := by
  let t := firstRetryGap merge 0
  let allocated := ReleaseRetry.allocated t key 4
  let written := firstRetrySent merge 0
  change ComposedStep Original allocated settledGrantMail .daemon (.fleet (.send 4)) none written settledGrantMail
  have quiet : allocated.native.pendingInput = none :=
    (ReleaseRetry.allocatedKeepsBuffer t key 4).trans (firstOriginalRetryCut merge 0).1.quiet
  exact localEdge (firstRetryEdges merge 0).2 quiet

private theorem originalPrefixBeginThird (merge : OpaqueMerge.State) : OriginalPrefixEdge merge 28 := by
  let written := firstRetrySent merge 0
  change ComposedStep Original written settledGrantMail .daemon (.fleet (.beginRelease 3)) none
    (originalBeginsQueued written 3) settledGrantMail
  have quiet : written.native.pendingInput = none :=
    (ReleaseRetry.transmittedKeepsBuffer (ReleaseRetry.allocated (firstRetryGap merge 0) key 4) key 4).trans
      ((ReleaseRetry.allocatedKeepsBuffer (firstRetryGap merge 0) key 4).trans (firstOriginalRetryCut merge 0).1.quiet)
  exact localEdge (firstRetryLetsReleaseBegin merge 0) quiet

private theorem originalPrefixBeforeRetry (merge : OpaqueMerge.State) (n : Nat)
    (after : 12 ≤ n) (before : n < 26) : OriginalPrefixEdge merge n := by
  have phase : n = 12 ∨ n = 13 ∨ n = 14 ∨ n = 15 ∨ n = 16 ∨ n = 17 ∨ n = 18 ∨ n = 19 ∨
      n = 20 ∨ n = 21 ∨ n = 22 ∨ n = 23 ∨ n = 24 ∨ n = 25 := by omega
  rcases phase with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl
  · exact localEdge (sendOriginal merge) rfl
  · exact localEdge (queuedPauseAfterSend merge) rfl
  · exact localEdge (.ingress _ _ rfl) rfl
  · exact ⟨connectInSecondPause merge, rfl, .inr (.inr ⟨.ready 3, rfl,
      (show NativeUrgency.handles (.ready 3) (.acceptReady 3) from .inl rfl)⟩)⟩
  · exact localEdge (firstReleaseOpensChoiceAtZero merge) rfl
  · exact localEdge (readsReleaseChoice merge 0) rfl
  · exact localEdge (livePauseTick _ _ (choiceClockFrame merge 0 0)) rfl
  · obtain ⟨time, duty, openDuty, fresh, live⟩ := choiceClockValues merge 0 1
    exact localEdge
      (nudgeRelease (choiceClockFrame merge 0 1) duty (Nat.le_of_eq time.symm) openDuty fresh live
        (choiceNudgeWriter merge 0 1)) rfl
  · exact localEdge (replaceReleaseChoice merge 0).1 rfl
  · exact localEdge (replaceReleaseChoice merge 0).2 rfl
  · exact localEdge (firstRetryGapEdges merge 0).1 (choiceReplacementFacts merge 0).2.2.2.2.2.1
  · exact localEdge (firstRetryGapEdges merge 0).2.1 rfl
  · exact localEdge (firstRetryGapEdges merge 0).2.2.1 rfl
  · exact localEdge (firstRetryGapEdges merge 0).2.2.2 rfl

private theorem originalReleasePrefixStep (merge : OpaqueMerge.State) (n : Nat) (before : n < 29) :
    OriginalPrefixEdge merge n := by
  by_cases common : n < 12
  · have here : n ≤ 12 := by omega
    have next : n + 1 ≤ 12 := by omega
    have notChoice : n ≠ 16 := by omega
    unfold OriginalPrefixEdge
    simp only [originalReleasePrefixState, originalReleasePrefixEvent, originalReleasePrefixOwner,
      here, next, common, notChoice, ite_true, ite_false]
    exact sharedReleasePrefix merge n common Original (.inl rfl)
  by_cases towardsRetry : n < 26
  · exact originalPrefixBeforeRetry merge n (by omega) towardsRetry
  rcases (show n = 26 ∨ n = 27 ∨ n = 28 by omega) with rfl | rfl | rfl
  · exact originalPrefixAllocate merge
  · exact originalPrefixSendRetry merge
  · exact originalPrefixBeginThird merge

private def originalReleasePrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 29 where
  state := originalReleasePrefixState merge
  sender := releasePrefixSender
  owner := originalReleasePrefixOwner
  event := originalReleasePrefixEvent
  senderEvent := releasePrefixSenderEvent
  valid := originalReleasePrefixStep merge

#print axioms originalReleasePrefix

private def pulseTicket (s : RuleRunner.State) : StartClock := ⟨key, .architect, s.fleet.now + 1⟩

private structure ActiveRetry (s : RuleRunner.State) (ep id : Nat) : Prop where
  active : (fleet s).release = .active ep
  operator : s.fleet.releaseActor = some actor
  configured : s.native.limits = some {}
  detached : s.modeIssue = none
  ungapped : s.gap = none
  quiet : s.native.pendingInput = none
  noQueue : s.native.pendingRelease = none
  pending : s.fleet.pending id (pulseTicket s)
  sent : s.fleet.sent id = some ()
  cap : s.fleet.backoffCap ≤ 1
  noSavedReady : ∀ id, s.native.savedReady id = none

private def failedPulse (s : RuleRunner.State) (id : SessionId) : RuleRunner.State :=
  ReleaseRetry.timedOut (elapsed s) id (pulseTicket s)

private def lastPulseSample (s : RuleRunner.State) (id : SessionId) : RuleRunner.State :=
  elapsed (failedPulse s id)

private def pulseGap (s : RuleRunner.State) (ep id : Nat) : RuleRunner.State :=
  gapAfter (lastPulseSample s id) ep

private theorem pulseTimeoutAndBackoff {s : RuleRunner.State} {ep id : Nat} (frame : ActiveRetry s ep id) :
    RuleRunner.Step Original s .daemon (.fleet .tick) (elapsed s) ∧
    RuleRunner.Step Original (elapsed s) .daemon (.fleet (.timeout id)) (failedPulse s id) ∧
    RuleRunner.Step Original (failedPulse s id) .daemon (.fleet .tick) (lastPulseSample s id) ∧
    ((fleet (lastPulseSample s id)).engine.retries key |>.getD {}).nextAt ≤
      (lastPulseSample s id).fleet.now := by
  let overdue := elapsed s
  have expires : ReleaseRetry.TimeoutCut overdue id (pulseTicket s) :=
    ⟨frame.configured, frame.quiet, frame.ungapped, frame.detached, frame.pending, frame.sent,
      State.noProtectedReady (frame.noSavedReady id), Nat.le_refl _⟩
  exact ⟨originalReleaseTick s frame.configured frame.detached frame.ungapped frame.quiet,
    ReleaseRetry.timeout expires,
    originalReleaseTick (failedPulse s id) frame.configured frame.detached frame.ungapped frame.quiet,
    ReleaseRetry.expiredRetryDue (s := overdue) (id := id) (ticket := pulseTicket s) rfl frame.cap⟩

private theorem pulseAfterFailureFields {s : RuleRunner.State} {ep id : Nat} (frame : ActiveRetry s ep id) :
    let p := lastPulseSample s id
    (fleet p).release = .active ep ∧ p.fleet.releaseActor = some actor ∧ p.native.limits = some {} ∧
    p.modeIssue = none ∧ p.gap = none ∧ p.native.pendingInput = none ∧ p.native.pendingRelease = none := by
  refine ⟨frame.active, frame.operator, frame.configured, frame.detached, frame.ungapped, frame.quiet, ?_⟩
  have one : (elapsed s).native.pendingRelease = none := by
    change (s.native.pendingRelease.bind _) = none
    rw [frame.noQueue]
    rfl
  have two : (failedPulse s id).native.pendingRelease = none := by
    change ((elapsed s).native.pendingRelease.bind _) = none
    rw [one]
    rfl
  change ((failedPulse s id).native.pendingRelease.bind _) = none
  rw [two]
  rfl

private theorem pulseEnds {s : RuleRunner.State} {ep id : Nat} (frame : ActiveRetry s ep id) :
    let p := lastPulseSample s id
    RuleRunner.Step Original p .daemon (.queueRelease (ep + 1) actor) (queueNext p ep) ∧
    RuleRunner.Step Original (queueNext p ep) .daemon (.releaseEndInput ep) (ended p ep) ∧
    RuleRunner.Step Original (ended p ep) .daemon (.fleet (.finishRelease ep)) (pulseGap s ep id) := by
  let p := lastPulseSample s id
  obtain ⟨active, owner, configured, detached, ungapped, quiet, noQueue⟩ := pulseAfterFailureFields frame
  exact ⟨.queueRelease _ _ _ _ active (Nat.lt_succ_self _) noQueue, .releaseEndInput _ _,
    originalReleaseConcludes p ep active owner configured detached ungapped quiet⟩

private theorem activeRetryFromSent {s : RuleRunner.State} {last ep id : Nat}
    (configured : s.native.limits = some {}) (detached : s.modeIssue = none)
    (ungapped : s.gap = none) (quiet : s.native.pendingInput = none)
    (ready : (fleet s).release = .ready last) (queued : s.native.pendingRelease = some (ep, actor))
    (inFlight : s.fleet.pending id (pulseTicket s)) (sent : s.fleet.sent id = some ())
    (cap : s.fleet.backoffCap ≤ 1) (noSaved : ∀ j, s.native.savedReady j = none) :
    ActiveRetry (originalBeginsQueued s ep) ep id := by
  refine ⟨rfl, rfl, configured, detached, ungapped, quiet, ?_, inFlight, sent, cap, noSaved⟩
  change (s.native.pendingRelease.bind fun x => match (fleet s).release, Fleet.Release.active ep with
    | .ready _, .active _ => none | _, _ => some x) = none
  rw [queued, ready] <;> rfl

private theorem firstRetryInFlight (merge : OpaqueMerge.State) :
    let s := firstRetrySent merge 0
    s.fleet.pending 4 (pulseTicket s) ∧ s.fleet.sent 4 = some () := by
  let t := firstRetryGap merge 0
  have held : ReleaseRetry.RetryCut t key 4 issue := (firstOriginalRetryCut merge 0).1
  let s := ReleaseRetry.transmitted (ReleaseRetry.allocated t key 4) key 4
  have delivery : s.fleet.pending 4 (ReleaseRetry.startTicket t key) ∧ s.fleet.sent 4 = some () :=
    ReleaseRetry.transmittedPending (key := key) held.unanswered
  have limit : t.fleet.startLimit = 1 := rfl
  have time : s.fleet.now = t.fleet.now := rfl
  have sameClock : ReleaseRetry.startTicket t key = pulseTicket s := by
    change (⟨key, .architect, t.fleet.now + t.fleet.startLimit⟩ : StartClock) =
      ⟨key, .architect, s.fleet.now + 1⟩
    rw [time, limit]
  exact ⟨sameClock ▸ delivery.1, delivery.2⟩

private theorem sentRetryNativeFrame (s : RuleRunner.State) (id : SessionId) :
    let sent := ReleaseRetry.transmitted (ReleaseRetry.allocated s key id) key id
    sent.native.limits = s.native.limits ∧ sent.modeIssue = s.modeIssue ∧
      sent.gap = s.gap ∧ sent.native.pendingInput = s.native.pendingInput ∧
      sent.native.savedReady = s.native.savedReady :=
  ⟨rfl, rfl, rfl, rfl, rfl⟩

private theorem firstActiveRetry (merge : OpaqueMerge.State) :
    ActiveRetry (originalReleasePrefixState merge 29) 3 4 := by
  let gap := firstRetryGap merge 0
  let sent := ReleaseRetry.transmitted (ReleaseRetry.allocated gap key 4) key 4
  have held : ReleaseRetry.RetryCut gap key 4 issue := (firstOriginalRetryCut merge 0).1
  have delivery : sent.fleet.pending 4 (pulseTicket sent) ∧ sent.fleet.sent 4 = some () :=
    firstRetryInFlight merge
  have frame : sent.native.limits = gap.native.limits ∧ sent.modeIssue = gap.modeIssue ∧
      sent.gap = gap.gap ∧ sent.native.pendingInput = gap.native.pendingInput ∧
      sent.native.savedReady = gap.native.savedReady := sentRetryNativeFrame gap 4
  have cfg := frame.1.trans held.configured
  have detached := frame.2.1.trans held.unattached
  have ungapped := frame.2.2.1.trans held.ungapped
  have quiet := frame.2.2.2.1.trans held.quiet
  have ready : (fleet sent).release = .ready 2 := rfl
  have cap : sent.fleet.backoffCap ≤ 1 := Nat.le_refl 1
  have saved : ∀ j, gap.native.savedReady j = none := by intro j; rfl
  change ActiveRetry (originalBeginsQueued sent 3) 3 4
  exact activeRetryFromSent cfg detached ungapped quiet ready (firstRetryQueued merge 0)
    delivery.1 delivery.2 cap (fun j => (congrFun frame.2.2.2.2 j).trans (saved j))

theorem configuredOriginalTimeoutCycle (merge : OpaqueMerge.State) :
    let s := originalReleasePrefixState merge 29
    RuleRunner.Step Original s .daemon (.fleet .tick) (elapsed s) ∧
    RuleRunner.Step Original (elapsed s) .daemon (.fleet (.timeout 4)) (failedPulse s 4) ∧
    RuleRunner.Step Original (failedPulse s 4) .daemon (.fleet .tick) (lastPulseSample s 4) ∧
    RuleRunner.Step Original (lastPulseSample s 4) .daemon (.queueRelease 4 actor)
      (queueNext (lastPulseSample s 4) 3) ∧
    RuleRunner.Step Original (queueNext (lastPulseSample s 4) 3) .daemon (.releaseEndInput 3)
      (ended (lastPulseSample s 4) 3) ∧
    RuleRunner.Step Original (ended (lastPulseSample s 4) 3) .daemon (.fleet (.finishRelease 3)) (pulseGap s 3 4) := by
  obtain ⟨tick, failure, backoff, _⟩ := pulseTimeoutAndBackoff (firstActiveRetry merge)
  exact ⟨tick, failure, backoff, pulseEnds (firstActiveRetry merge)⟩

#print axioms configuredOriginalTimeoutCycle


private structure RetrySeries (s : RuleRunner.State) (ep id : Nat) : Prop where
  pulse : ActiveRetry s ep id
  startLimit : s.fleet.startLimit = 1
  issue : (world s).dispatch.issues 0 = some issue
  slots : (fleet s).occupied = [CloseCleanup.reservation]
  grant : (fleet s).grantReplies 3 = some (.committed ⟨0, 2⟩)
  held : (world s).daemon.slots = [0]
  noPersonWait : (world s).daemon.personWaits 0 = none
  noWork : ∀ i request, (world s).dispatch.work i request = none
  noFence : s.native.drain.control 0 = none
  history : ∀ j a, (world s).daemon.attempts j = some a →
    j ≤ id ∧ a.key = key ∧ a.role = .architect ∧ (j ≠ id → a.phase = .ended)
  fresh : ∀ j > id, s.fleet.starts j = none ∧ s.fleet.results j = none ∧
    (s.native.drain.rows 0).effects (.start, j) = none ∧
    (s.native.drain.rows 0).effects (.executionGrant, j) = none ∧
    (s.native.drain.rows 0).receipts (.start, j) = none ∧
    (s.native.drain.rows 0).dispositions (.start, j) = none

private theorem pulseGapDrain {s : RuleRunner.State} {ep id} (frame : ActiveRetry s ep id) :
    (pulseGap s ep id).native.drain = s.native.drain := by
  calc
    _ = (lastPulseSample s id).native.drain := gapKeepsDrain _ _ frame.active
    _ = (failedPulse s id).native.drain := passiveDrain (.inl rfl)
    _ = (elapsed s).native.drain := ReleaseRetry.expiredDrainUnchanged _ _ _
    _ = _ := passiveDrain (.inl rfl)

private theorem pulseGapAttempts (s : RuleRunner.State) (ep id : Nat) :
    (world (pulseGap s ep id)).daemon.attempts =
      put (world s).daemon.attempts id (some ⟨key, .architect, .ended⟩) :=
  ReleaseRetry.expiredAttemptFrame (elapsed s) id (pulseTicket s)

private theorem pulseGapHistory {s : RuleRunner.State} {ep id} (series : RetrySeries s ep id) {j a}
    (found : (world (pulseGap s ep id)).daemon.attempts j = some a) :
    j ≤ id ∧ a.key = key ∧ a.role = .architect ∧ a.phase = .ended := by
  rw [pulseGapAttempts] at found
  by_cases atExpired : j = id
  · subst j
    have fixed : (⟨key, .architect, .ended⟩ : Attempt) = a :=
      Option.some.inj (by simpa [put] using found)
    subst a
    exact ⟨Nat.le_refl _, rfl, rfl, rfl⟩
  · have before : (world s).daemon.attempts j = some a := by simpa [put, atExpired] using found
    obtain ⟨bound, field, role, ended⟩ := series.history j a before
    exact ⟨bound, field, role, ended atExpired⟩

private theorem originalGapNativeFields (p : RuleRunner.State) (ep : Nat)
    (active : p.fleet.fleet.release = .active ep) (configured : p.native.limits = some {})
    (quiet : p.native.pendingInput = none) :
    (gapAfter p ep).native.limits = some {} ∧ (gapAfter p ep).native.pendingInput = none ∧
      (gapAfter p ep).native.pendingRelease = some (ep + 1, actor) := by
  simp [gapAfter, ended, queueNext, capture, NativeState.captureFleet, NativeState.afterFleet,
    NativeState.recordReleaseEnd, setRelease, active, configured, quiet]

private theorem pulseGapNative {s : RuleRunner.State} {ep id : Nat} (frame : ActiveRetry s ep id) :
    let t := pulseGap s ep id
    t.native.limits = some {} ∧ t.native.pendingInput = none ∧ t.native.pendingRelease = some (ep + 1, actor) := by
  obtain ⟨active, _, configured, _, _, quiet, _⟩ := pulseAfterFailureFields frame
  exact originalGapNativeFields (lastPulseSample s id) ep active configured quiet

private theorem pulseGapFresh {s : RuleRunner.State} {ep id j : Nat} (series : RetrySeries s ep id)
    (later : id < j) :
    let t := pulseGap s ep id
    t.fleet.starts j = none ∧ t.fleet.results j = none ∧
    (t.native.drain.rows 0).effects (.start, j) = none ∧
    (t.native.drain.rows 0).effects (.executionGrant, j) = none ∧
    (t.native.drain.rows 0).receipts (.start, j) = none ∧
    (t.native.drain.rows 0).dispositions (.start, j) = none := by
  obtain ⟨ticket, result, empty⟩ := series.fresh j later
  have atOther : j ≠ id := by omega
  refine ⟨ticket, ?_, ?_⟩
  · change put s.fleet.results id (some (.timedOut (s.fleet.now + 1))) j = none
    simp [put, atOther, result]
  · rw [pulseGapDrain series.pulse]
    exact empty

private theorem pulseFreshRetry {s : RuleRunner.State} {ep id : Nat} (series : RetrySeries s ep id) :
    let t := pulseGap s ep id
    ReleaseRetry.RetryCut t key (id + 1) issue ∧
    (∀ j ticket, ¬ t.fleet.pending j ticket) ∧
    (∀ k, (fleet t).admission.wanted k → k = key) := by
  let t := pulseGap s ep id
  obtain ⟨configured, quiet, _⟩ := pulseGapNative series.pulse
  obtain ⟨ticket, result, empty, _⟩ := pulseGapFresh series (Nat.lt_succ_self id)
  have slots : (fleet t).occupied = [CloseCleanup.reservation] := series.slots
  refine ⟨{
    configured := configured
    quiet := quiet
    ungapped := series.pulse.ungapped
    unattached := series.pulse.detached
    queuePermit := trivial
    openRelease := ⟨ep, rfl⟩
    slot := ⟨CloseCleanup.reservation, by rw [slots]; exact List.mem_cons_self .., rfl, .inr ⟨_, series.grant⟩⟩
    listedSlot := ?_
    issue := series.issue
    current := rfl
    active := .inl rfl
    unborn := ?_
    noPriorTicket := ticket
    unanswered := result
    noPriorEffect := empty
    modeGuard := Rules.permitsEpochZero _ _ _ rfl
    decider := ?_
    idFresh := fun i request _ found => (vacantAt (series.noWork i request) found).elim
    openMode := ?_
    notWorking := ?_
    notWaiting := ?_
    due := (pulseTimeoutAndBackoff series.pulse).2.2.2 }, ?_, ?_⟩
  · change 0 ∈ (world s).daemon.slots
    rw [series.held]
    exact List.mem_cons_self ..
  · cases written : (world t).daemon.attempts (id + 1) with
    | none => rfl
    | some a =>
      have bound : id + 1 ≤ id := (pulseGapHistory series (j := id + 1) (a := a) written).1
      exact False.elim (Nat.not_succ_le_self _ bound)
  · have same : (NativeDrain.world t.fleet).dispatch.issues 0 = some issue := series.issue
    have metadata : (t.native.drain.ledger t.fleet 0).phase = .active .a2 ∧
        (t.native.drain.ledger t.fleet 0).epoch = 0 := by
      unfold NativeDrain.State.ledger
      rw [pulseGapDrain series.pulse, series.noFence, same]
      exact ⟨rfl, rfl⟩
    exact ⟨issue, same, rfl, rfl, metadata.1, metadata.2⟩
  · change (t.native.drain.ledger t.fleet 0).activeAt issue ⟨id + 1, .start, .a2, 0⟩
    unfold NativeDrain.Ledger.activeAt NativeDrain.State.ledger
    rw [pulseGapDrain series.pulse, series.noFence]
    have same : (NativeDrain.world t.fleet).dispatch.issues 0 = some issue := series.issue
    rw [same]
    exact ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
  · rintro ⟨j, a, found, _, _, live⟩
    have ended := (pulseGapHistory series found).2.2.2
    rcases live with running | pending
    · cases ended.symm.trans running
    · cases ended.symm.trans pending
  · rintro ⟨_, _, found, _⟩
    exact vacantAt series.noPersonWait found
  · intro j timer pending
    have ended := (pulseGapHistory series pending.2.2).2.2.2
    cases ended
  · intro k wanted
    obtain ⟨_, r, present, same, _⟩ := wanted
    change r ∈ (fleet t).occupied at present
    rw [slots] at present
    obtain rfl := List.mem_singleton.mp present
    exact same.symm

private def pulseAllocated (s : RuleRunner.State) (ep id : Nat) : RuleRunner.State :=
  ReleaseRetry.allocated (pulseGap s ep id) key (id + 1)

private def pulseSent (s : RuleRunner.State) (ep id : Nat) : RuleRunner.State :=
  ReleaseRetry.transmitted (pulseAllocated s ep id) key (id + 1)

private def originalCycleNext (s : RuleRunner.State) (ep id : Nat) : RuleRunner.State :=
  originalBeginsQueued (pulseSent s ep id) (ep + 1)

private theorem pulseSentQueue {s : RuleRunner.State} {ep id : Nat} (series : RetrySeries s ep id) :
    (pulseSent s ep id).native.pendingRelease = some (ep + 1, actor) :=
  ReleaseRetry.transmittedKeepsQueued (last := ep) rfl (pulseGapNative series.pulse).2.2

private theorem pulseContinues {s : RuleRunner.State} {ep id : Nat} (series : RetrySeries s ep id) :
    let g := pulseGap s ep id
    let a := pulseAllocated s ep id
    let t := pulseSent s ep id
    RuleRunner.Step Original g .daemon (.fleet (.start key (id + 1))) a ∧
    RuleRunner.Step Original a .daemon (.fleet (.send (id + 1))) t ∧
    RuleRunner.Step Original t .daemon (.fleet (.beginRelease (ep + 1))) (originalCycleNext s ep id) := by
  obtain ⟨cut, settled, one⟩ := pulseFreshRetry series
  obtain ⟨_, _, _, arrival, receipt, final⟩ := pulseGapFresh series (Nat.lt_succ_self id)
  have moves := ReleaseRetry.retryThenSend cut rfl rfl rfl rfl arrival receipt final
  have noWork : ∀ i request, (world (pulseGap s ep id)).dispatch.work i request = none := series.noWork
  exact ⟨moves.1, moves.2,
    readyToQueuedRelease cut.configured cut.unattached cut.ungapped cut.quiet rfl
      (pulseSentQueue series) (Nat.lt_succ_self _) (ReleaseRetry.canReenterAfterSend settled one noWork)⟩

private theorem pulseSeriesNext {s : RuleRunner.State} {ep id : Nat} (series : RetrySeries s ep id) :
    RetrySeries (originalCycleNext s ep id) (ep + 1) (id + 1) := by
  let t := originalCycleNext s ep id
  let g := pulseGap s ep id
  let sent := pulseSent s ep id
  have cut := (pulseFreshRetry series).1
  have transmitted := ReleaseRetry.transmittedPending (key := key) cut.unanswered
  have inFlight : sent.fleet.pending (id + 1) (pulseTicket sent) := by
    have limit : g.fleet.startLimit = 1 := series.startLimit
    change sent.fleet.pending (id + 1) ⟨key, .architect, g.fleet.now + 1⟩
    have registered : sent.fleet.pending (id + 1) (ReleaseRetry.startTicket g key) := transmitted.1
    unfold ReleaseRetry.startTicket at registered
    rw [limit] at registered
    exact registered
  have noSaved : ∀ j, sent.native.savedReady j = none := by
    intro j
    have toGap : sent.native.savedReady = g.native.savedReady :=
      (captureKeepsSavedReady _ _ _ _).trans (captureKeepsSavedReady _ _ _ _)
    have before : g.native.savedReady = s.native.savedReady :=
      (gapKeepsSavedReady _ _).trans ((captureKeepsSavedReady _ _ _ _).trans
        ((captureKeepsSavedReady _ _ _ _).trans (captureKeepsSavedReady _ _ _ _)))
    exact (congrArg (fun table => table j) (toGap.trans before)).trans (series.pulse.noSavedReady j)
  have active : ActiveRetry t (ep + 1) (id + 1) :=
    activeRetryFromSent cut.configured cut.unattached cut.ungapped cut.quiet rfl
      (pulseSentQueue series) inFlight transmitted.2 series.pulse.cap noSaved
  have finalFrame : t.native.drain = sent.native.drain := by
    change (capture sent (.beginRelease (ep + 1))
      (setRelease sent.fleet (.active (ep + 1)) (some actor))).native.drain = _
    exact passiveDrain (.inr (.inr (.inr ⟨ep + 1, rfl⟩)))
  refine {
    pulse := active
    startLimit := series.startLimit
    issue := series.issue
    slots := series.slots
    grant := series.grant
    held := series.held
    noPersonWait := series.noPersonWait
    noWork := series.noWork
    noFence := ?_
    history := ?_
    fresh := ?_ }
  · change t.native.drain.control 0 = none
    rw [finalFrame]
    change (ReleaseRetry.transmitted (ReleaseRetry.allocated g key (id + 1)) key (id + 1)).native.drain.control 0 = none
    rw [ReleaseRetry.transmissionKeepsControl, pulseGapDrain series.pulse]
    exact series.noFence
  · intro j a found
    change put (world g).daemon.attempts (id + 1) (some pending) j = some a at found
    by_cases fresh : j = id + 1
    · subst j
      have same : pending = a := Option.some.inj (by simpa [put] using found)
      subst a
      exact ⟨Nat.le_refl _, rfl, rfl, fun no => (no rfl).elim⟩
    · have old : (world g).daemon.attempts j = some a := by simpa [put, fresh] using found
      obtain ⟨earlier, owner, role, ended⟩ := pulseGapHistory series old
      exact ⟨Nat.le_trans earlier (Nat.le_succ id), owner, role, fun _ => ended⟩
  · intro j later
    have other : j ≠ id + 1 := by omega
    obtain ⟨noTicket, noResult, noStart, noGrant, noReceipt, noDisposition⟩ := pulseGapFresh series (j := j) (by omega)
    obtain ⟨intent, receipt, disposition⟩ :=
      ReleaseRetry.transmissionLeavesOtherDrain (s := g) (key := key) other 0 .start
    have grant := (ReleaseRetry.transmissionLeavesOtherDrain (s := g) (key := key) other 0 .executionGrant).1
    refine ⟨?_, noResult, ?_, ?_, ?_, ?_⟩
    · change put g.fleet.starts (id + 1) (some (ReleaseRetry.startTicket g key)) j = none
      rw [put, ite_eq_right other]
      exact noTicket
    · rw [finalFrame]; exact intent.trans noStart
    · rw [finalFrame]; exact grant.trans noGrant
    · rw [finalFrame]; exact receipt.trans noReceipt
    · rw [finalFrame]; exact disposition.trans noDisposition

private def startAddress (s : NativeState) (id : SessionId) :=
  let d := s.drain.rows 0
  (d.effects (.start, id), d.effects (.executionGrant, id), d.receipts (.start, id), d.dispositions (.start, id))

private inductive BootAddressEvent : TimedFleet.Event → Prop
  | created (i : IssueId) : BootAddressEvent (.base (.engine (.engine (.create i))))
  | eligible (i : IssueId) : BootAddressEvent (.base (.admission (.eligibility i)))
  | reserved (id : Nat) : BootAddressEvent (.base (.admission (.reserve id)))
  | granted (id : Nat) : BootAddressEvent (.base (.admission (.reply id)))
  | started (k : EscalationKey) : BootAddressEvent (.start k 3)
  | sent : BootAddressEvent (.send 3)
  | ready : BootAddressEvent (.connected 3)
  | paused (ep : Nat) : BootAddressEvent (.beginRelease ep)
  | finished (ep : Nat) : BootAddressEvent (.finishRelease ep)

private theorem bootCaptureNoOther (s : NativeState) (f t : TimedFleet.State) {e : TimedFleet.Event}
    (atBoot : BootAddressEvent e) {id : SessionId} (other : id ≠ 3) :
    startAddress (s.captureFleet f e t) id = startAddress s id := by
  have vacant {kind : OpaqueModeDrain.Kind} (localKind : kind = .start ∨ kind = .executionGrant) :
      NativeDrain.captureQueue s.drain f t e 0 (kind, id) = none := by
    rcases localKind with rfl | rfl <;> cases atBoot <;> try rfl
    case started k =>
      change (if decide (3 = id ∧ k.issue = 0 ∧ f.starts id = none) &&
          (t.starts id).any (fun c => decide (c.key = k)) then
        ((NativeDrain.world f).dispatch.issues 0).map
          (fun x => (⟨id, .start, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect))
        else none) = none
      simp [Ne.symm other]
    case sent => simp [NativeDrain.captureQueue, other]
  have noReceipt : NativeDrain.captureCommit f t e 0 (.start, id) = false := by
    cases atBoot <;> try rfl
    simp [NativeDrain.captureCommit, Ne.symm other]
  have start := vacant (.inl rfl)
  have grant := vacant (.inr rfl)
  unfold startAddress NativeState.captureFleet
  split <;> simp [NativeDrain.State.afterFleet, start, grant, noReceipt]

private theorem verdictKeepsOtherAddress (merge : OpaqueMerge.State) {j : SessionId} (other : j ≠ 3) :
    startAddress (grantLaunchState merge 2).native j = startAddress (grantLaunchState merge 1).native j := by
  let origin := grantLaunchState merge 1
  let endFleet := (grantLaunchState merge 2).fleet
  have capture := bootCaptureNoOther origin.native origin.fleet endFleet (.eligible 0) other
  exact capture

private theorem readyKeepsOtherAddress (merge : OpaqueMerge.State) {j : SessionId} (other : j ≠ 3) :
    startAddress (connectedAtPause merge).native j = startAddress (readyAtPause merge).native j := by
  let b := readyAtPause merge
  let t := (connectedAtPause merge).fleet
  have capture := bootCaptureNoOther b.native b.fleet t .ready other
  exact capture

private theorem launchAddressAfterIntent (merge : OpaqueMerge.State) {j : SessionId} (other : j ≠ 3) :
    startAddress (starting merge).native j = (none, none, none, none) := by
  have opened : startAddress (grantLaunchState merge 1).native j = startAddress (grantLaunchState merge 0).native j :=
    bootCaptureNoOther _ _ _ (.created 0) other
  have eligible := verdictKeepsOtherAddress merge other
  have reserved : startAddress (grantLaunchState merge 3).native j = startAddress (grantLaunchState merge 2).native j :=
    bootCaptureNoOther _ _ _ (.reserved 3) other
  have admitted : startAddress (grantLaunchState merge 4).native j = startAddress (grantLaunchState merge 3).native j :=
    bootCaptureNoOther _ _ _ (.granted 3) other
  have started : startAddress (starting merge).native j = startAddress (grantLaunchState merge 4).native j :=
    bootCaptureNoOther _ _ _ (.started key) other
  exact started.trans (admitted.trans (reserved.trans (eligible.trans (opened.trans rfl))))

private theorem sameDrainStartAddress (s t : NativeState) (j : SessionId)
    (same : s.drain = t.drain) : startAddress s j = startAddress t j := by
  unfold startAddress
  rw [same]

private theorem readChoiceAddressFrame (merge : OpaqueMerge.State) {j : SessionId} (other : j ≠ 3) :
    startAddress (readReleaseChoice merge 0).native j = (none, none, none, none) := by
  let a : NativeState := (readReleaseChoice merge 0).native
  let b : NativeState := (connectedAtPause merge).native
  have sameDrain : a.drain = b.drain := rfl
  calc
    _ = startAddress b j := sameDrainStartAddress a b j sameDrain
    _ = startAddress (readyAtPause merge).native j := readyKeepsOtherAddress merge other
    _ = startAddress (drainedPause merge).native j := rfl
    _ = startAddress (sent merge).native j := bootCaptureNoOther _ _ _ (.paused 2) other
    _ = startAddress (reopened merge).native j := bootCaptureNoOther _ _ _ .sent other
    _ = startAddress (finishing merge).native j := bootCaptureNoOther _ _ _ (.finished 1) other
    _ = startAddress (paused merge).native j := rfl
    _ = startAddress (starting merge).native j := bootCaptureNoOther _ _ _ (.paused 1) other
    _ = _ := launchAddressAfterIntent merge other
private theorem unpackStartAddress (s : NativeState) (j : SessionId)
    (frame : startAddress s j = (none, none, none, none)) :
    let d := s.drain.rows 0
    d.effects (.start, j) = none ∧ d.effects (.executionGrant, j) = none ∧
      d.receipts (.start, j) = none ∧ d.dispositions (.start, j) = none :=
  ⟨congrArg Prod.fst frame, congrArg (fun x => x.2.1) frame,
    congrArg (fun x => x.2.2.1) frame, congrArg (fun x => x.2.2.2) frame⟩

private theorem readChoiceKeepsOtherAddresses (merge : OpaqueMerge.State) {j : SessionId} (other : j ≠ 3) :
    let d := (readReleaseChoice merge 0).native.drain.rows 0
    d.effects (.start, j) = none ∧ d.effects (.executionGrant, j) = none ∧
      d.receipts (.start, j) = none ∧ d.dispositions (.start, j) = none :=
  unpackStartAddress (readReleaseChoice merge 0).native j (readChoiceAddressFrame merge other)

private theorem firstRetrySeries (merge : OpaqueMerge.State) :
    RetrySeries (originalReleasePrefixState merge 29) 3 4 := by
  let t := originalReleasePrefixState merge 29
  let gap := firstRetryGap merge 0
  let old := choiceReplacementCut merge 0
  let emitted := firstRetrySent merge 0
  have first := firstOriginalRetryCut merge 0
  have snapshot := steppedReleaseData (readReleaseChoice merge 0) 1
  obtain ⟨active, _, _, _, _, _, _, drain⟩ := choiceReplacementFacts merge 0
  have gapDrain : gap.native.drain = (readReleaseChoice merge 0).native.drain :=
    (gapKeepsDrain (elapsed old) 2 active).trans ((passiveDrain (.inl rfl)).trans drain)
  have beginDrain : t.native.drain = emitted.native.drain := by
    change (capture emitted (.beginRelease 3) (setRelease emitted.fleet (.active 3) (some actor))).native.drain = _
    exact passiveDrain (.inr (.inr (.inr ⟨3, rfl⟩)))
  have attempts : (world t).daemon.attempts = put
      (put (put (put (fun _ => none) 3 (some pending)) 3 (some CloseCleanup.architect))
        3 (some ⟨key, .architect, .ended⟩)) 4 (some pending) := by
    exact rfl
  refine {
    pulse := firstActiveRetry merge
    startLimit := rfl
    issue := first.1.issue
    slots := congrArg (fun f => f.fleet.occupied) snapshot
    grant := congrArg (fun f => f.fleet.grantReplies 3) snapshot
    held := congrArg (fun f => f.fleet.engine.world.daemon.slots) snapshot
    noPersonWait := congrArg (fun f => f.fleet.engine.world.daemon.personWaits 0) snapshot
    noWork := first.2.2.2
    noFence := ?_
    history := ?_
    fresh := ?_ }
  · change t.native.drain.control 0 = none
    rw [beginDrain]
    change (ReleaseRetry.transmitted (ReleaseRetry.allocated gap key 4) key 4).native.drain.control 0 = none
    rw [ReleaseRetry.transmissionKeepsControl, gapDrain]
    rfl
  · intro j a stored
    rw [attempts] at stored
    by_cases latest : j = 4
    · subst j
      have same : pending = a := Option.some.inj stored
      subst a
      exact ⟨Nat.le_refl _, rfl, rfl, fun h => (h rfl).elim⟩
    · by_cases prior : j = 3
      · subst j
        have same : (⟨key, .architect, .ended⟩ : Attempt) = a := Option.some.inj stored
        subst a
        exact ⟨by decide, rfl, rfl, fun _ => rfl⟩
      · simp [put, latest, prior] at stored
  · intro j later
    have firstId : j ≠ 3 := by omega
    have retryId : j ≠ 4 := by omega
    obtain ⟨noIntent, noGrant, noReceipt, noDisposition⟩ := readChoiceKeepsOtherAddresses merge firstId
    obtain ⟨intent, receipt, disposition⟩ :=
      ReleaseRetry.transmissionLeavesOtherDrain (s := gap) (key := key) retryId 0 .start
    have grant := (ReleaseRetry.transmissionLeavesOtherDrain (s := gap) (key := key) retryId 0 .executionGrant).1
    refine ⟨?_, ?_, ?_, ?_, ?_, ?_⟩
    · change put (put (fun _ : SessionId => none) 3 (some ticket))
        4 (some (ReleaseRetry.startTicket gap key)) j = none
      simp [put, firstId, retryId]
    · change put (fun _ : SessionId => (none : Option StartResult)) 3 (some (.running 0)) j = none
      simp [put, firstId]
    · change (t.native.drain.rows 0).effects (.start, j) = none
      rw [beginDrain]
      exact intent.trans (by rw [gapDrain]; exact noIntent)
    · change (t.native.drain.rows 0).effects (.executionGrant, j) = none
      rw [beginDrain]
      exact grant.trans (by rw [gapDrain]; exact noGrant)
    · change (t.native.drain.rows 0).receipts (.start, j) = none
      rw [beginDrain]
      exact receipt.trans (by rw [gapDrain]; exact noReceipt)
    · change (t.native.drain.rows 0).dispositions (.start, j) = none
      rw [beginDrain]
      exact disposition.trans (by rw [gapDrain]; exact noDisposition)

private def originalRounds (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => originalReleasePrefixState merge 29
  | n + 1 => originalCycleNext (originalRounds merge n) (3 + n) (4 + n)

private theorem originalRoundSeries (merge : OpaqueMerge.State) (n : Nat) :
    RetrySeries (originalRounds merge n) (3 + n) (4 + n) := by
  induction n with
  | zero => exact firstRetrySeries merge
  | succ _ ih => exact pulseSeriesNext ih

private def originalRoundState (merge : OpaqueMerge.State) (q phase : Nat) : RuleRunner.State :=
  let s := originalRounds merge q
  let p := lastPulseSample s (4 + q)
  match phase with
  | 0 => s
  | 1 => elapsed s
  | 2 => failedPulse s (4 + q)
  | 11 => queueNext p (3 + q)
  | 12 => ended p (3 + q)
  | 13 => pulseGap s (3 + q) (4 + q)
  | 14 => pulseAllocated s (3 + q) (4 + q)
  | 15 => pulseSent s (3 + q) (4 + q)
  | _ => p

private def originalRoundEvent (q phase : Nat) : RuleRunner.Event :=
  match phase with
  | 0 | 2 => .fleet .tick
  | 1 => .fleet (.timeout (4 + q))
  | 10 => .queueRelease (3 + q + 1) actor
  | 11 => .releaseEndInput (3 + q)
  | 12 => .fleet (.finishRelease (3 + q))
  | 13 => .fleet (.start key (4 + q + 1))
  | 14 => .fleet (.send (4 + q + 1))
  | 15 => .fleet (.beginRelease (3 + q + 1))
  | _ => .fleet releaseSample

private theorem originalCycleEdges (merge : OpaqueMerge.State) (q j : Nat) (bounded : j < 16) :
    ComposedStep Original (originalRoundState merge q j) settledGrantMail .daemon (originalRoundEvent q j) none
      (originalRoundState merge (if j + 1 = 16 then q + 1 else q) ((j + 1) % 16)) settledGrantMail := by
  have series := originalRoundSeries merge q
  have ⟨tick, timeout, backoff, _⟩ := pulseTimeoutAndBackoff series.pulse
  have ⟨queue, marked, finish⟩ := pulseEnds series.pulse
  have ⟨retry, send, pause⟩ := pulseContinues series
  have cut := (pulseFreshRetry series).1
  have frame := pulseAfterFailureFields series.pulse
  have sample := releaseSampleStep (rules := Original) rfl frame.2.2.2.2.1 frame.2.2.2.1 frame.2.2.2.2.2.1
  rcases j with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | j
  · exact localEdge tick series.pulse.quiet
  · exact localEdge timeout series.pulse.quiet
  · exact localEdge backoff series.pulse.quiet
  · exact localEdge sample frame.2.2.2.2.2.1
  · exact localEdge sample frame.2.2.2.2.2.1
  · exact localEdge sample frame.2.2.2.2.2.1
  · exact localEdge sample frame.2.2.2.2.2.1
  · exact localEdge sample frame.2.2.2.2.2.1
  · exact localEdge sample frame.2.2.2.2.2.1
  · exact localEdge sample frame.2.2.2.2.2.1
  · exact localEdge queue frame.2.2.2.2.2.1
  · exact localEdge marked frame.2.2.2.2.2.1
  ·
    have quiet : (ended (lastPulseSample (originalRounds merge q) (4 + q)) (3 + q)).native.pendingInput = none := by
      simp [ended, queueNext, NativeState.recordReleaseEnd, frame.1, frame.2.2.2.2.2.1]
    exact localEdge finish quiet
  · exact localEdge retry cut.quiet
  · exact localEdge send cut.quiet
  · exact localEdge pause cut.quiet
  · omega

private def originalReleaseTail (merge : OpaqueMerge.State) : Runner Original where
  state n := originalRoundState merge (n / 16) (n % 16)
  event n := originalRoundEvent (n / 16) (n % 16)
  owner _ := .daemon
  sender _ := settledGrantMail
  senderEvent _ := none
  valid n := by
    have bound := Nat.mod_lt n (by decide : 0 < 16)
    have div : (n + 1) / 16 = if n % 16 + 1 = 16 then n / 16 + 1 else n / 16 := by
      split <;> omega
    have modEq : (n + 1) % 16 = (n % 16 + 1) % 16 := by omega
    simpa only [Nat.not_lt_zero, ite_false, div, modEq] using originalCycleEdges merge (n / 16) (n % 16) bound

#print axioms originalReleaseTail

private theorem originalPrefixCarry (merge : OpaqueMerge.State) : (originalReleasePrefix merge).ReleaseCarry := by
  intro n before ep active missing
  have atFirstOrSecond : n = 9 ∨ n = 10 ∨ n = 11 ∨ (14 ≤ n ∧ n ≤ 25) := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
      _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
    all_goals first | omega | cases active
  rcases atFirstOrSecond with rfl | rfl | rfl | atSecond
  · have fixed : ep = 1 := (Fleet.Release.active.inj active).symm
    subst ep
    exact .inl ⟨10, by decide, by decide, rfl, rfl⟩
  · have fixed : ep = 1 := (Fleet.Release.active.inj active).symm
    subst ep
    exact .inl ⟨10, by decide, by decide, rfl, rfl⟩
  · have fixed : ep = 1 := (Fleet.Release.active.inj active).symm
    subst ep
    cases missing
  · have current : (fleet ((originalReleasePrefix merge).state n)).release = .active 2 := by
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
        _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
      all_goals first | rfl | omega
    have fixed : ep = 2 := (Fleet.Release.active.inj (current.symm.trans active)).symm
    subst ep
    by_cases endedNow : n = 25
    · subst n
      cases missing
    · exact .inl ⟨24, by omega, by decide, rfl, rfl⟩

private def originalRepeatedRun (merge : OpaqueMerge.State) : Runner Original :=
  (originalReleasePrefix merge).join (originalReleaseTail merge) rfl rfl rfl

private noncomputable def mutantRepeatedRun (merge : OpaqueMerge.State) : Runner skipsDrain :=
  (repeatBootPrefix merge).join (paddedRepeatedRun merge) rfl rfl rfl

private theorem mutantRepeatedTemporal (merge : OpaqueMerge.State) : Temporal (mutantRepeatedRun merge) :=
  (repeatBootPrefix merge).temporalJoin (paddedRepeatedRun merge) rfl rfl rfl
    (repeatBootCarry merge) (paddedRepeatedTemporal merge)

private theorem originalRoundClock (merge : OpaqueMerge.State) (n : Nat) :
    (originalRounds merge n).fleet.now = (originalRounds merge 0).fleet.now + 2 * n := by
  induction n with
  | zero => rfl
  | succ n ih =>
    change (originalRounds merge n).fleet.now + 1 + 1 = (originalRounds merge 0).fleet.now + 2 * (n + 1)
    rw [ih]
    omega

private theorem originalRoundClockRuns (merge : OpaqueMerge.State) : ClockRuns (originalReleaseTail merge) := by
  intro n deadline
  let q := max n deadline
  have bound : n ≤ q ∧ deadline ≤ q := ⟨Nat.le_max_left .., Nat.le_max_right ..⟩
  refine ⟨16 * q, by omega, ?_⟩
  change deadline ≤ (originalRoundState merge (16 * q / 16) (16 * q % 16)).fleet.now
  have div : 16 * q / 16 = q := by omega
  have modEq : 16 * q % 16 = 0 := by omega
  rw [div, modEq]
  change deadline ≤ (originalRounds merge q).fleet.now
  rw [originalRoundClock]
  omega

private theorem originalRoundOperator (merge : OpaqueMerge.State) : ReleaseOperatorService (originalReleaseTail merge) := by
  intro n episode active unended
  let q := n / 16
  let j := n % 16
  change (fleet (originalRoundState merge q j)).release = .active episode at active
  have series := originalRoundSeries merge q
  have later := pulseAfterFailureFields series.pulse
  have inRound : j ≤ 12 := by
    by_cases earlier : j ≤ 12
    · exact earlier
    have last : j = 13 ∨ j = 14 ∨ j = 15 := by dsimp [j] at *; omega
    rcases last with k | k | k <;> rw [k] at active <;> cases active
  have exactEpisode : episode = 3 + q := by
    rcases j with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | k
    all_goals first | omega | exact Fleet.Release.active.inj (active.symm.trans series.pulse.active)
  subst episode
  have notMarked : j ≤ 11 := by
    by_cases atEnd : j = 12
    · change (originalRoundState merge q j).native.releaseEnds (3 + q) = none at unended
      rw [atEnd] at unended
      have done : (originalRoundState merge q 12).native.releaseEnds (3 + q) = some () := by
        simp [originalRoundState, ended, queueNext, NativeState.recordReleaseEnd, later.1, put]
      rw [done] at unended
      cases unended
    · omega
  have div : (16 * q + 11) / 16 = q := by omega
  have modEq : (16 * q + 11) % 16 = 11 := by omega
  refine ⟨16 * q + 11, by dsimp [q, j] at *; omega, ?_, ?_⟩
  · change (fleet (originalRoundState merge ((16 * q + 11) / 16) ((16 * q + 11) % 16))).release = _
    rw [div, modEq]
    exact later.1
  · change originalRoundEvent ((16 * q + 11) / 16) ((16 * q + 11) % 16) = _
    rw [div, modEq] <;> rfl

#print axioms originalPrefixCarry
#print axioms mutantRepeatedTemporal
#print axioms originalRoundOperator

private theorem sameRepeatInput {n : Nat} (noReady : n ≠ 14) (noRead : n ≠ 17) :
    (repeatedInputs false).at n = (repeatedInputs true).at n := by
  simp [repeatedInputs, repeatTakes, noReady, noRead]

private theorem mutantBeforeReady (merge : OpaqueMerge.State) (n : Nat) (before : n < 14) :
    ¬ Seen (mutantRepeatedRun merge) n (.send 3) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals first | omega | (intro actual; cases actual)

private theorem mutantCannotReadAtChoice (merge : OpaqueMerge.State) (duty : DutyId) (attempt : SessionId) :
    ¬ DutyIntakeOffered (mutantRepeatedRun merge) 17 duty attempt := by
  rintro ⟨k, current, _⟩
  change (world ((repeatedRun merge).state 1)).currentArchitect k attempt at current
  exact noRepeatedReader merge 1 k attempt current

private theorem repeatedCausalArrivals (merge : OpaqueMerge.State) :
    CausalArrivals (originalRepeatedRun merge) (mutantRepeatedRun merge)
      (repeatedInputs true) (repeatedInputs false) := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro n id ready cause
    by_cases early : n = 14
    · subst n
      have exactId : id = 3 := (Input.ready.inj (Option.some.inj ready)).symm
      subst id
      obtain ⟨m, before, _, sent⟩ := cause
      exact (mutantBeforeReady merge m before sent.1).elim
    by_cases read : n = 17
    · subst n; cases ready
    exact sameRepeatInput early read
  · intro n id ready _
    by_cases early : n = 14
    · subst n; cases ready
    by_cases read : n = 17
    · subst n; cases ready
    exact (sameRepeatInput early read).symm
  · intro n req reply _
    by_cases early : n = 14
    · subst n; cases reply
    by_cases read : n = 17
    · subst n; cases reply
    exact sameRepeatInput early read
  · intro n req reply _
    by_cases early : n = 14
    · subst n; cases reply
    by_cases read : n = 17
    · subst n; cases reply
    exact (sameRepeatInput early read).symm
  · intro n stop feed _
    by_cases early : n = 14
    · subst n; cases feed
    by_cases read : n = 17
    · subst n; cases feed
    exact sameRepeatInput early read
  · intro n stop feed _
    by_cases early : n = 14
    · subst n; cases feed
    by_cases read : n = 17
    · subst n; cases feed
    exact (sameRepeatInput early read).symm
  · intro n duty attempt receipt offer
    by_cases early : n = 14
    · subst n; cases receipt
    by_cases read : n = 17
    · subst n
      exact (mutantCannotReadAtChoice merge duty attempt offer).elim
    exact sameRepeatInput early read
  · intro n duty attempt receipt _
    by_cases early : n = 14
    · subst n; cases receipt
    by_cases read : n = 17
    · subst n; cases receipt
    exact (sameRepeatInput early read).symm

private theorem originalFinishesRepeatedly (merge : OpaqueMerge.State) (k : Nat) :
    ∃ m ≥ k, ∃ episode, Seen (originalRepeatedRun merge) m (.finishRelease episode) := by
  let q := k
  let m := 16 * q + 12
  refine ⟨29 + m, by dsimp [q, m]; omega, 3 + q, ?_⟩
  have seen := (originalReleasePrefix merge).joinEventAtTail (originalReleaseTail merge) rfl rfl rfl m
  change (originalRepeatedRun merge).event (29 + m) = _ at seen
  change timedEvent ((originalRepeatedRun merge).event (29 + m)) = _
  rw [seen]
  have dv : m / 16 = q := by dsimp [m]; omega
  have md : m % 16 = 12 := by dsimp [m]; omega
  change timedEvent (originalRoundEvent (m / 16) (m % 16)) = _
  rw [dv, md] <;> rfl

private theorem mutantFinishesRepeatedly (merge : OpaqueMerge.State) (k : Nat) :
    ∃ m ≥ k, ∃ episode, Seen (mutantRepeatedRun merge) m (.finishRelease episode) := by
  let q := k
  let m := releaseTakenIndex (5 * q + 3)
  have dv : (5 * q + 3) / 5 = q := by omega
  have md : (5 * q + 3) % 5 = 3 := by omega
  have atSample : m = 16 * q + 12 := by
    change 16 * ((5 * q + 3) / 5) + phaseTaken ((5 * q + 3) % 5) = _
    rw [dv, md] <;> rfl
  refine ⟨13 + m, by rw [atSample]; dsimp [q]; omega, 2 + q, ?_⟩
  have seen := (repeatBootPrefix merge).joinEventAtTail (paddedRepeatedRun merge) rfl rfl rfl m
  change (mutantRepeatedRun merge).event (13 + m) = _ at seen
  change timedEvent ((mutantRepeatedRun merge).event (13 + m)) = _
  rw [seen]
  have sampled : (paddedRepeatedRun merge).event m = (repeatedRun merge).event (5 * q + 3) :=
    (mutantSampling merge).event (5 * q + 3)
  rw [sampled]
  change timedEvent (roundEvent ((5 * q + 3) / 5) ((5 * q + 3) % 5)) = _
  rw [dv, md] <;> rfl

#print axioms repeatedCausalArrivals
#print axioms originalFinishesRepeatedly
#print axioms mutantFinishesRepeatedly

private theorem originalRoundAttempts (merge : OpaqueMerge.State) (q j : Nat) (bound : j < 16) :
    let s := originalRounds merge q
    let g := pulseGap s (3 + q) (4 + q)
    let rows := (world (originalRoundState merge q j)).daemon.attempts
    rows = (world s).daemon.attempts ∨ rows = (world g).daemon.attempts ∨
      rows = put (world g).daemon.attempts (4 + q + 1) (some pending) := by
  rcases j with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | j
  all_goals first | exact .inl rfl | exact .inr (.inl rfl) | exact .inr (.inr rfl) | omega

private theorem originalRoundAttemptPhases (merge : OpaqueMerge.State) (n id : Nat) (a : Attempt)
    (found : (world ((originalReleaseTail merge).state n)).daemon.attempts id = some a) :
    a.key = key ∧ a.role = .architect ∧ a.phase ≠ .running ∧ (id < 4 + n / 16 → a.phase = .ended) := by
  let q := n / 16
  let j := n % 16
  let s := originalRounds merge q
  let g := pulseGap s (3 + q) (4 + q)
  have series := originalRoundSeries merge q
  change (world (originalRoundState merge q j)).daemon.attempts id = some a at found
  rcases originalRoundAttempts merge q j (Nat.mod_lt _ (by decide)) with before | expired | new
  · rw [before] at found
    obtain ⟨_, root, role, ended⟩ := series.history id a found
    refine ⟨root, role, ?_, fun earlier => ended (Nat.ne_of_lt earlier)⟩
    intro running
    by_cases latest : id = 4 + q
    · subst id
      have known := series.pulse.pending.2.2
      have same : (⟨key, .architect, .pending⟩ : Attempt) = a := Option.some.inj (known.symm.trans found)
      subst a
      cases running
    · exact (by have ending := ended latest; cases ending.symm.trans running)
  · rw [expired] at found
    obtain ⟨_, root, role, ended⟩ := pulseGapHistory series found
    exact ⟨root, role, (fun running => by cases ended.symm.trans running), fun _ => ended⟩
  · rw [new] at found
    by_cases mostRecent : id = 4 + q + 1
    · subst id
      have same : pending = a := Option.some.inj (by simpa [put] using found)
      subst a
      exact ⟨rfl, rfl, (by intro impossible; cases impossible), fun earlier => by omega⟩
    · have old : (world g).daemon.attempts id = some a := by
        rw [put, ite_eq_right mostRecent] at found
        exact found
      obtain ⟨_, root, role, ended⟩ := pulseGapHistory series old
      exact ⟨root, role, (fun running => by cases ended.symm.trans running), fun _ => ended⟩

private theorem originalStartsRecur (merge : OpaqueMerge.State) :
    Services (originalReleaseTail merge) .daemon (fun e => ∃ id, timedEvent e = some (.start key id)) := by
  intro n _
  let q := n
  have dv : (16 * q + 13) / 16 = q := by omega
  have md : (16 * q + 13) % 16 = 13 := by omega
  refine ⟨16 * q + 13, by dsimp [q]; omega, rfl, 4 + q + 1, ?_⟩
  change timedEvent (originalRoundEvent ((16 * q + 13) / 16) ((16 * q + 13) % 16)) = _
  rw [dv, md] <;> rfl

private theorem originalNoLateTicket (merge : OpaqueMerge.State) {n id : Nat} {clock : StartClock}
    (late : id < 4 + n / 16) : ¬ ((originalReleaseTail merge).state n).fleet.pending id clock := by
  intro pending
  have ended := (originalRoundAttemptPhases merge n id _ pending.2.2).2.2.2 late
  cases ended

private theorem originalNoRoundReader (merge : OpaqueMerge.State) (n : Nat) (k : EscalationKey) (id : SessionId) :
    ¬ (world ((originalReleaseTail merge).state n)).currentArchitect k id := by
  rintro ⟨_, found⟩
  exact (originalRoundAttemptPhases merge n id _ found).2.2.1 rfl

#print axioms originalStartsRecur

private theorem mutantPaddedState (merge : OpaqueMerge.State) (n : Nat) :
    (mutantRepeatedRun merge).state (13 + n) = (repeatedRun merge).state (releaseSampleIndex n) :=
  (repeatBootPrefix merge).joinStateAtTail (paddedRepeatedRun merge) rfl rfl rfl n

private theorem mutantPaddedEvent (merge : OpaqueMerge.State) (n : Nat) :
    (mutantRepeatedRun merge).event (13 + n) =
      if n = releaseTakenIndex (releaseSampleIndex n) then (repeatedRun merge).event (releaseSampleIndex n)
      else .fleet releaseSample :=
  (repeatBootPrefix merge).joinEventAtTail (paddedRepeatedRun merge) rfl rfl rfl n

private theorem paddedTicketOrigin (merge : OpaqueMerge.State) {n : Nat} {c : StartClock}
    (written : StartWritten (mutantRepeatedRun merge) n 3 c) : n = 4 := by
  by_cases early : n < 13
  · have missing := written.1
    have allocated := written.2.1
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
    all_goals first
      | rfl
      | omega
      | (exfalso; change (none : Option StartClock) = some c at allocated; cases allocated)
      | (exfalso; change some ticket = none at missing; cases missing)
  · let k := n - 13
    have split : n = 13 + k := by dsimp [k]; omega
    have missing := written.1
    rw [split, mutantPaddedState, (repeatedPending merge (releaseSampleIndex k)).1] at missing
    cases missing

private theorem paddedTicketMode (merge : OpaqueMerge.State) :
    (project (mutantRepeatedRun merge) (repeatedInputs false)).attemptMode 3 = 0 := by
  let r := mutantRepeatedRun merge
  let observed := fun epoch => ∃ n c x, StartWritten r n 3 c ∧
    (world (r.state n)).dispatch.issues c.key.issue = some x ∧ x.modeEpoch = epoch
  classical
  change (if h : ∃ epoch, observed epoch then some (Classical.choose h) else none).getD 0 = 0
  split
  · rename_i origins
    obtain ⟨n, candidate, row, written, found, stamp⟩ := Classical.choose_spec origins
    have origin := paddedTicketOrigin merge written
    subst n
    have registered := written.2.1
    change some ticket = some candidate at registered
    have exactTicket := Option.some.inj registered
    subst candidate
    change some issue = some row at found
    have exactIssue := Option.some.inj found
    subst row
    exact stamp.symm
  · rfl

private theorem paddedTicketHasIssue (merge : OpaqueMerge.State) (n : Nat) (later : n ≥ 12) :
    (world ((mutantRepeatedRun merge).state n)).dispatch.issues 0 = some issue := by
  by_cases atFirst : n = 12
  · subst n; rfl
  · let k := n - 13
    have split : n = 13 + k := by dsimp [k]; omega
    rw [split, mutantPaddedState]
    exact repeatedIssue merge (releaseSampleIndex k)

private theorem paddedTicketStaysOwed (merge : OpaqueMerge.State) (n : Nat) (later : n ≥ 12) :
    ¬ StartSent (mutantRepeatedRun merge) n 3 key ∧
    ¬ StartNoLongerOwed (mutantRepeatedRun merge) (project (mutantRepeatedRun merge) (repeatedInputs false)) n 3 key := by
  have known := paddedTicketHasIssue merge n later
  have sent : ¬ Seen (mutantRepeatedRun merge) n (.send 3) := by
    intro seen
    by_cases atFirst : n = 12
    · subst n; cases seen
    · let k := n - 13
      have split : n = 13 + k := by dsimp [k]; omega
      change timedEvent ((mutantRepeatedRun merge).event n) = some (.send 3) at seen
      rw [split, mutantPaddedEvent] at seen
      split at seen
      · exact (neverChoseSendOrCancel merge (releaseSampleIndex k)).1 seen
      · cases seen
  refine ⟨fun h => sent h.1, ?_⟩
  rintro (notCurrent | ⟨row, found, badMode⟩ | ⟨i, cancelled⟩)
  · exact notCurrent ⟨issue, known, rfl, .inl rfl⟩
  · have exactRow := Option.some.inj (known.symm.trans found)
    subst row
    exact badMode (paddedTicketMode merge).symm
  · change (mutantRepeatedRun merge).event n = .drain (.cancelStart i 3) at cancelled
    by_cases atFirst : n = 12
    · subst n; cases cancelled
    · let k := n - 13
      have split : n = 13 + k := by dsimp [k]; omega
      rw [split, mutantPaddedEvent] at cancelled
      split at cancelled
      · exact (neverChoseSendOrCancel merge (releaseSampleIndex k)).2 i cancelled
      · cases cancelled

private theorem paddedSendAvailability (merge : OpaqueMerge.State) :
    let r := mutantRepeatedRun merge
    JointLaunchAvailability r (project r (repeatedInputs false)) (.send 3 ticket) := by
  dsimp only
  intro first recurrent k later
  have beyond : first ≤ max k 13 := Nat.le_trans later (Nat.le_max_left ..)
  obtain ⟨m, after, offered⟩ := recurrent (max k 13) beyond
  have past := Nat.le_trans (Nat.le_max_right k 13) after
  let j := m - 13
  have index : m = 13 + j := by dsimp [j]; omega
  have atTail := mutantPaddedState merge j
  let sample := releaseSampleIndex j
  let s := (repeatedRun merge).state sample
  refine ⟨m, Nat.le_trans (Nat.le_max_left ..) after, offered, ?_, ?_⟩
  · intro cursor tracked
    rw [index, atTail] at tracked
    have missing : s.gap = none := congrArg (fun x => x.2.1) (roundTransport merge sample)
    rw [missing] at tracked
    cases tracked
  · rw [index, atTail]
    have empty : s.native.drain.control key.issue = none :=
      congrArg (fun control => control key.issue) (recurringDrainControl merge sample)
    change (s.native.drain.ledger s.fleet key.issue).process ≠ .crashed
    unfold NativeDrain.State.ledger
    rw [empty]
    cases (NativeDrain.world s.fleet).dispatch.issues key.issue <;> (intro impossible; cases impossible)

private theorem mutantRepeatedRefutes (merge : OpaqueMerge.State) :
    ¬ ReleaseProgress (mutantRepeatedRun merge) (project (mutantRepeatedRun merge) (repeatedInputs false)) :=
  undrainedTicketBreaksReleaseProgress (n := 11) (episode := 1) (id := 3) (ticket := ticket)
    rfl rfl ⟨rfl, rfl, rfl, rfl⟩ (paddedTicketStaysOwed merge 12 (by decide)).2 (paddedSendAvailability merge)
    ⟨13, by decide, (by intro impossible; cases impossible), fun n after before => by
      have sample : n = 12 := by omega
      subst n
      exact ⟨(paddedTicketStaysOwed merge 12 (by decide)).1, (paddedTicketStaysOwed merge 13 (by decide)).2,
        (by intro impossible; cases impossible)⟩⟩

#print axioms mutantRepeatedRefutes

private def roundCommands (q phase : Nat) : Option Input :=
  match phase with
  | 10 => some (.releaseQueued (3 + q) actor)
  | 11 => some (.releaseEnd (2 + q))
  | _ => none

private theorem repeatedCommandsAfterFirstReady (n : Nat) (late : 18 ≤ n) :
    repeatedCommands n = roundCommands ((n - 13) / 16) ((n - 13) % 16) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | n
  all_goals first | omega | rfl

private theorem originalRoundInput (n : Nat) :
    (repeatedInputs true).at (29 + n) = roundCommands (n / 16 + 1) (n % 16) := by
  have first : 18 ≤ 29 + n := by omega
  have turn : (29 + n - 13) / 16 = n / 16 + 1 := by omega
  have phase : (29 + n - 13) % 16 = n % 16 := by omega
  simp only [repeatedInputs, FairContinuation.atSampleScript, repeatTakes, Bool.true_or, ite_true]
  rw [repeatedCommandsAfterFirstReady _ first, turn, phase]

private theorem mutantRoundInput (n : Nat) :
    (repeatedInputs false).at (13 + n) = roundCommands (n / 16) (n % 16) := by
  by_cases late : 5 ≤ n
  · have enough : 18 ≤ 13 + n := by omega
    have noReady : 13 + n ≠ 14 := by omega
    have noRead : 13 + n ≠ 17 := by omega
    rw [sameRepeatInput noReady noRead]
    simp only [repeatedInputs, FairContinuation.atSampleScript, repeatTakes, Bool.true_or, ite_true]
    rw [repeatedCommandsAfterFirstReady _ enough]
    have exactIndex : 13 + n - 13 = n := by omega
    rw [exactIndex]
  · rcases n with _ | _ | _ | _ | _ | n <;> first | rfl | omega

private def paddedRoundEvent (q phase : Nat) : RuleRunner.Event :=
  if phase = phaseTaken (paddedPhase phase) then roundEvent q (paddedPhase phase) else .fleet releaseSample

private theorem paddedEventByPhase (merge : OpaqueMerge.State) (n : Nat) :
    (paddedRepeatedRun merge).event n = paddedRoundEvent (n / 16) (n % 16) := by
  have taken : n = releaseTakenIndex (releaseSampleIndex n) ↔ n % 16 = phaseTaken (paddedPhase (n % 16)) := by
    unfold releaseTakenIndex
    rw [paddedDiv, paddedMod]
    omega
  by_cases selected : n = releaseTakenIndex (releaseSampleIndex n)
  · have phase := taken.mp selected
    change (if n = releaseTakenIndex (releaseSampleIndex n) then
      roundEvent (releaseSampleIndex n / 5) (releaseSampleIndex n % 5) else .fleet releaseSample) = _
    rw [ite_eq_left selected, paddedDiv, paddedMod, paddedRoundEvent, ite_eq_left phase]
  · have phase : n % 16 ≠ phaseTaken (paddedPhase (n % 16)) := fun h => selected (taken.mpr h)
    change (if n = releaseTakenIndex (releaseSampleIndex n) then
      roundEvent (releaseSampleIndex n / 5) (releaseSampleIndex n % 5) else .fleet releaseSample) = _
    rw [ite_eq_right selected, paddedRoundEvent, ite_eq_right phase]

private theorem originalTailEvent (merge : OpaqueMerge.State) (n : Nat) :
    (originalRepeatedRun merge).event (29 + n) = originalRoundEvent (n / 16) (n % 16) :=
  (originalReleasePrefix merge).joinEventAtTail (originalReleaseTail merge) rfl rfl rfl n

private theorem mutantTailEvent (merge : OpaqueMerge.State) (n : Nat) :
    (mutantRepeatedRun merge).event (13 + n) = paddedRoundEvent (n / 16) (n % 16) :=
  ((repeatBootPrefix merge).joinEventAtTail (paddedRepeatedRun merge) rfl rfl rfl n).trans (paddedEventByPhase merge n)


private noncomputable def repeatedArm (merge : OpaqueMerge.State) (bad : Bool) : Runner (undrainedPolicy bad) := by
  cases bad
  · exact originalRepeatedRun merge
  · exact mutantRepeatedRun merge

private def commonRoundEvent (bad : Bool) (q phase : Nat) : RuleRunner.Event :=
  if bad then paddedRoundEvent (q + 1) phase else originalRoundEvent q phase

private theorem shiftedRound (n : Nat) :
    (16 + n) / 16 = n / 16 + 1 ∧ (16 + n) % 16 = n % 16 := by
  constructor <;> omega

private theorem repeatArmLateEvent (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (repeatedArm merge bad).event (29 + n) = commonRoundEvent bad (n / 16) (n % 16) := by
  cases bad
  · exact originalTailEvent merge n
  · have aligned : 29 + n = 13 + (16 + n) := by omega
    rw [aligned]
    change (mutantRepeatedRun merge).event (13 + (16 + n)) = paddedRoundEvent (n / 16 + 1) (n % 16)
    rw [mutantTailEvent, (shiftedRound n).1, (shiftedRound n).2]

private theorem repeatArmLateInput (bad : Bool) (n : Nat) :
    (repeatedInputs (!bad)).at (29 + n) = roundCommands (n / 16 + 1) (n % 16) := by
  cases bad
  · exact originalRoundInput n
  · have aligned : 29 + n = 13 + (16 + n) := by omega
    rw [aligned]
    change (repeatedInputs false).at (13 + (16 + n)) = _
    rw [mutantRoundInput, (shiftedRound n).1, (shiftedRound n).2]

private theorem repeatArmLateOwner (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (repeatedArm merge bad).owner (29 + n) = .daemon ∧
    (repeatedArm merge bad).senderEvent (29 + n) = none := by
  cases bad
  · exact ⟨(originalReleasePrefix merge).joinOwnerAtTail (originalReleaseTail merge) rfl rfl rfl n,
      (originalReleasePrefix merge).joinSenderEventAtTail (originalReleaseTail merge) rfl rfl rfl n⟩
  · have aligned : 29 + n = 13 + (16 + n) := by omega
    rw [aligned]
    exact ⟨(repeatBootPrefix merge).joinOwnerAtTail (paddedRepeatedRun merge) rfl rfl rfl (16 + n),
      (repeatBootPrefix merge).joinSenderEventAtTail (paddedRepeatedRun merge) rfl rfl rfl (16 + n)⟩

private theorem mutantRoundQueuedActor (merge : OpaqueMerge.State) (q : Nat) :
    (roundState merge q 4).native.pendingRelease = some (2 + q + 1, actor) := by
  have frame := elapsedFrame (repeatsFrame merge q)
  simp [roundState, gapAfter, ended, queueNext, capture, NativeState.captureFleet, NativeState.afterFleet,
    NativeState.recordReleaseEnd, setRelease, frame.active]

private theorem repeatArmQueuedBeforeBegin (merge : OpaqueMerge.State) (bad : Bool) (q : Nat) :
    let m := 29 + (16 * q + 15)
    ((repeatedArm merge bad).state m).native.pendingRelease = some (4 + q, actor) ∧
    (timed ((repeatedArm merge bad).state (m + 1))).releaseActor = some actor := by
  let n := 16 * q + 15
  have dv : n / 16 = q := by dsimp [n]; omega
  have md : n % 16 = 15 := by dsimp [n]; omega
  have dv' : (n + 1) / 16 = q + 1 := by dsimp [n]; omega
  have md' : (n + 1) % 16 = 0 := by dsimp [n]; omega
  cases bad
  · have before := (originalReleasePrefix merge).joinStateAtTail (originalReleaseTail merge) rfl rfl rfl n
    have after := (originalReleasePrefix merge).joinStateAtTail (originalReleaseTail merge) rfl rfl rfl (n + 1)
    have before' : (originalRepeatedRun merge).state (29 + n) = _ := before
    have after' : (originalRepeatedRun merge).state (29 + (n + 1)) = _ := after
    change ((originalRepeatedRun merge).state (29 + n)).native.pendingRelease = _ ∧
      (timed ((originalRepeatedRun merge).state (29 + n + 1))).releaseActor = _
    rw [Nat.add_assoc 29 n 1, before', after']
    have queued := pulseSentQueue (originalRoundSeries merge q)
    change (originalRoundState merge (n / 16) (n % 16)).native.pendingRelease = _ ∧
      (timed (originalRoundState merge ((n + 1) / 16) ((n + 1) % 16))).releaseActor = _
    rw [dv, md, dv', md']
    exact ⟨by rw [show 4 + q = 3 + q + 1 by omega]; exact queued, (originalRoundSeries merge (q + 1)).pulse.operator⟩
  · have phase : (16 + n) % 16 = 15 := (shiftedRound n).2.trans md
    have quotient : (16 + n) / 16 = q + 1 := by rw [(shiftedRound n).1, dv]
    have phase' : (16 + (n + 1)) % 16 = 0 := (shiftedRound (n + 1)).2.trans md'
    have quotient' : (16 + (n + 1)) / 16 = q + 2 := by rw [(shiftedRound (n + 1)).1, dv']
    have beginIndex : 29 + n = 13 + (16 + n) := by omega
    have nextIndex : 29 + n + 1 = 13 + (16 + (n + 1)) := by omega
    change ((mutantRepeatedRun merge).state (29 + n)).native.pendingRelease = _ ∧
      (timed ((mutantRepeatedRun merge).state (29 + n + 1))).releaseActor = _
    rw [nextIndex, beginIndex, mutantPaddedState, mutantPaddedState]
    change (roundState merge (releaseSampleIndex (16 + n) / 5) (releaseSampleIndex (16 + n) % 5)).native.pendingRelease = _ ∧
      (timed (roundState merge (releaseSampleIndex (16 + (n + 1)) / 5) (releaseSampleIndex (16 + (n + 1)) % 5))).releaseActor = _
    rw [paddedDiv, paddedMod, paddedDiv, paddedMod, phase, quotient, phase', quotient']
    exact ⟨by rw [show 4 + q = 2 + (q + 1) + 1 by omega]; exact mutantRoundQueuedActor merge (q + 1),
      (repeatsFrame merge (q + 2)).owner⟩

private theorem repeatArmLateBegin (merge : OpaqueMerge.State) (bad : Bool)
    (n ep : Nat) (begin : Seen (repeatedArm merge bad) (29 + n) (.beginRelease ep)) :
    ∃ m < 29 + n, ∃ a, (repeatedInputs (!bad)).at m = some (.releaseQueued ep a) ∧
      ((repeatedArm merge bad).state (29 + n)).native.pendingRelease = some (ep, a) ∧
      (timed ((repeatedArm merge bad).state (29 + n + 1))).releaseActor = some a := by
  let q := n / 16
  let phase := n % 16
  have known : timedEvent (commonRoundEvent bad q phase) = some (.beginRelease ep) := by
    have seen := repeatArmLateEvent merge bad n
    change timedEvent ((repeatedArm merge bad).event (29 + n)) = _ at begin
    rwa [seen] at begin
  have exactPhase : phase = 15 ∧ ep = 4 + q := by
    have bound : phase < 16 := Nat.mod_lt _ (by decide)
    rcases phase with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | phase <;>
      cases bad <;> first | omega | cases known
    all_goals exact ⟨rfl, by omega⟩
  have step : n = 16 * q + 15 := by dsimp [q, phase] at *; omega
  have dq : (16 * q + 10) / 16 = q := by omega
  have mq : (16 * q + 10) % 16 = 10 := by omega
  have input := repeatArmLateInput bad (16 * q + 10)
  rw [dq, mq] at input
  have queued := repeatArmQueuedBeforeBegin merge bad q
  rw [step, exactPhase.2]
  have exactInput : (repeatedInputs (!bad)).at (29 + (16 * q + 10)) = some (.releaseQueued (4 + q) actor) := by
    change (repeatedInputs (!bad)).at (29 + (16 * q + 10)) =
      some (Input.releaseQueued (3 + (q + 1)) actor) at input
    rwa [show 3 + (q + 1) = 4 + q by omega] at input
  exact ⟨29 + (16 * q + 10), by omega, actor, exactInput, queued.1, queued.2⟩

#print axioms repeatArmLateBegin

private def commonPrefixEvent (bad : Bool) (n : Nat) : RuleRunner.Event :=
  if bad then
    if n < 13 then releasePrefixEvent n else paddedRoundEvent 0 (n - 13)
  else originalReleasePrefixEvent n

private theorem repeatArmEarly (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (early : n < 29) :
    (repeatedArm merge bad).owner n = (if bad then releasePrefixOwner n else originalReleasePrefixOwner n) ∧
    (repeatedArm merge bad).event n = commonPrefixEvent bad n ∧
    (repeatedArm merge bad).senderEvent n = releasePrefixSenderEvent n := by
  cases bad
  · exact ((originalReleasePrefix merge).joinBefore (originalReleaseTail merge) rfl rfl rfl).2 n early
  · let boot := repeatBootPrefix merge
    let suffix := paddedRepeatedRun merge
    by_cases common : n < 13
    · have observed := (boot.joinBefore suffix rfl rfl rfl).2 n common
      change (mutantRepeatedRun merge).owner n = releasePrefixOwner n ∧
        (mutantRepeatedRun merge).event n = commonPrefixEvent true n ∧
        (mutantRepeatedRun merge).senderEvent n = releasePrefixSenderEvent n
      refine ⟨observed.1, ?_, observed.2.2⟩
      unfold commonPrefixEvent
      simp only [ite_true, common]
      exact observed.2.1
    · let q := n - 13
      have eq : n = 13 + q := by dsimp [q]; omega
      have small : q < 16 := by omega
      have noWire : releasePrefixSenderEvent n = none := by
        rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega
      have daemon : releasePrefixOwner n = .daemon := by
        have noBoot : ¬ n < 5 := by omega
        have noOffer : n ≠ 5 := by omega
        simp [releasePrefixOwner, noBoot, noOffer]
      have event := (boot.joinEventAtTail suffix rfl rfl rfl q).trans (paddedEventByPhase merge q)
      rw [Nat.div_eq_of_lt small, Nat.mod_eq_of_lt small] at event
      change (mutantRepeatedRun merge).owner n = _ ∧ (mutantRepeatedRun merge).event n = _ ∧
        (mutantRepeatedRun merge).senderEvent n = _
      refine ⟨?_, ?_, ?_⟩
      · change (mutantRepeatedRun merge).owner n = releasePrefixOwner n
        rw [daemon, eq]
        exact boot.joinOwnerAtTail suffix rfl rfl rfl q
      · change (mutantRepeatedRun merge).event n = (if n < 13 then _ else _)
        rw [ite_eq_right common]
        change (mutantRepeatedRun merge).event n = paddedRoundEvent 0 q
        rw [eq]
        exact event
      · rw [noWire, eq]
        exact boot.joinSenderEventAtTail suffix rfl rfl rfl q

private structure ReleaseInputSample (bad : Bool) (n : Nat) (e : RuleRunner.Event)
    (p : Part) (w : Option SenderAction) (i : Option Input) : Prop where
  native : ∀ a, nativeInputAt e = some a → i = some a
  nativeBack : ∀ a, a.isNativeIntake → i = some a → nativeInputAt e = some a
  ready : ∀ id, i = some (.ready id) ↔ e = .ingress (.ready id)
  readyAt : ∀ id, e = .ingress (.ready id) → bad = false ∧ n = 14 ∧ id = 3
  stop : ∀ item, i = some (.stopFeed item) ↔ e = .ingress (.stopFeed item)
  noStop : ∀ item, e ≠ .ingress (.stopFeed item)
  connectedAt : ∀ id, timedEvent e = some (.connected id) → bad = false ∧ n = 15 ∧ id = 3
  noAnswer : ∀ ask, timedEvent e ≠ some (.base (.engine (.engine (.answerAsk ask))))
  rawEnd : ∀ ep, i = some (.releaseEnd ep) ↔ e = .releaseEndInput ep
  noLoss : ∀ id, e ≠ .request (.lose id)
  noDisconnect : e ≠ .gap .disconnect
  noAgent : p ≠ .agent
  arrivedAt : ∀ req, w = some (.arrive req) → n = 6 ∧ req = .grant 3
  acceptedAt : ∀ req, i = some (.senderAccepted req) → n = 6 ∧ req = .grant 3
  noReplyLoss : ∀ req, w ≠ some (.lose req)
  noSilence : ∀ req, w ≠ some (.silence req)
  noController : p ≠ .controller
  dispatch : ∀ event, p = .dispatch → timedEvent e = some event → DispatchCommand event → i = some (.dispatch event)

attribute [local simp] releaseSample originalReleasePrefixEvent originalReleasePrefixOwner
attribute [local simp] releasePrefixEvent releasePrefixOwner releasePrefixSenderEvent
attribute [local simp] nativeInputAt Input.isNativeIntake DispatchCommand timedEvent
attribute [local simp] RuleRunner.Event.capturedFleet NativeDuties.Event.timedEvent
attribute [local simp] RuleRunner.EligibilityVerdict.event

local macro "release_indices " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | tail)

private abbrev PrefixInputSample (bad : Bool) (n : Nat) :=
  ReleaseInputSample bad n (commonPrefixEvent bad n)
    (if bad then releasePrefixOwner n else originalReleasePrefixOwner n)
    (releasePrefixSenderEvent n) ((repeatedInputs (!bad)).at n)

local macro "prove_release_prefix_samples" n:Lean.Parser.Tactic.elimTarget "," bad:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| release_indices $n <;> first | omega |
    (cases $bad <;> constructor <;>
      simp [commonPrefixEvent, paddedRoundEvent, roundEvent, paddedPhase, phaseTaken,
        repeatedInputs, repeatTakes, repeatedCommands, grantLaunchOwner] <;>
      (intro a native same; subst a; cases native)))

private theorem commonPrefixInputsBoot (bad : Bool) (n : Nat) (early : n < 13) :
    PrefixInputSample bad n := by
  unfold PrefixInputSample
  prove_release_prefix_samples n, bad

private theorem commonPrefixInputsIntake (bad : Bool) (n : Nat) (lower : 13 ≤ n) (upper : n < 22) :
    PrefixInputSample bad n := by
  unfold PrefixInputSample
  prove_release_prefix_samples n, bad

private theorem commonPrefixInputsRetry (bad : Bool) (n : Nat) (lower : 22 ≤ n) (upper : n < 29) :
    PrefixInputSample bad n := by
  unfold PrefixInputSample
  prove_release_prefix_samples n, bad

private theorem commonPrefixInputSample (bad : Bool) (n : Nat) (early : n < 29) :
    PrefixInputSample bad n := by
  by_cases boot : n < 13
  · exact commonPrefixInputsBoot bad n boot
  by_cases intake : n < 22
  · exact commonPrefixInputsIntake bad n (by omega) intake
  exact commonPrefixInputsRetry bad n (by omega) early

private theorem commonRoundInputSample (bad : Bool) (q phase : Nat) (bounded : phase < 16) :
    ReleaseInputSample bad (29 + 16 * q + phase) (commonRoundEvent bad q phase) .daemon none
      (roundCommands (q + 1) phase) := by
  have endedEpisode : 2 + (q + 1) = 3 + q := by omega
  rcases phase with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | phase <;>
    first | omega | (cases bad <;> constructor <;> simp [commonRoundEvent, originalRoundEvent,
      paddedRoundEvent, roundEvent, paddedPhase, phaseTaken, roundCommands, Nat.add_assoc, endedEpisode])
  all_goals first | omega | (intro a native same; subst a; first | rfl | cases native)

private theorem repeatedInputSample (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    let r := repeatedArm merge bad
    ReleaseInputSample bad n (r.event n) (r.owner n) (r.senderEvent n) ((repeatedInputs (!bad)).at n) := by
  dsimp only
  by_cases early : n < 29
  · obtain ⟨owner, event, wire⟩ := repeatArmEarly merge bad n early
    rw [owner, event, wire]
    exact commonPrefixInputSample bad n early
  · let t := n - 29
    have split : n = 29 + t := by dsimp [t]; omega
    rw [split, repeatArmLateEvent, repeatArmLateInput, (repeatArmLateOwner merge bad t).1,
      (repeatArmLateOwner merge bad t).2]
    have q := commonRoundInputSample bad (t / 16) (t % 16) (Nat.mod_lt _ (by decide))
    have eq : 29 + 16 * (t / 16) + t % 16 = 29 + t := by omega
    rwa [eq] at q

#print axioms repeatedInputSample

private theorem repeatArmEarlyBegin (merge : OpaqueMerge.State) (bad : Bool)
    (n ep : Nat) (early : n < 29) (begin : Seen (repeatedArm merge bad) n (.beginRelease ep)) :
    (repeatedInputs (!bad)).at n = some (.releaseBegin ep) ∨
    ∃ m < n, ∃ a, (repeatedInputs (!bad)).at m = some (.releaseQueued ep a) ∧
      ((repeatedArm merge bad).state n).native.pendingRelease = some (ep, a) ∧
      (timed ((repeatedArm merge bad).state (n + 1))).releaseActor = some a := by
  have event : timedEvent (commonPrefixEvent bad n) = some (.beginRelease ep) := by
    have sampled := (repeatArmEarly merge bad n early).2.1
    change timedEvent ((repeatedArm merge bad).event n) = _ at begin
    rwa [sampled] at begin
  release_indices n <;> first | omega | (cases bad <;>
    simp [commonPrefixEvent, paddedRoundEvent, roundEvent, paddedPhase, phaseTaken] at event)
  all_goals subst ep
  all_goals first
    | exact .inl rfl
    | exact .inr ⟨9, by decide, actor, rfl, rfl, rfl⟩
    | exact .inr ⟨23, by decide, actor, rfl, rfl, rfl⟩

private theorem repeatArmBegin (merge : OpaqueMerge.State) (bad : Bool) (n ep : Nat)
    (begin : Seen (repeatedArm merge bad) n (.beginRelease ep)) :
    (repeatedInputs (!bad)).at n = some (.releaseBegin ep) ∨
    ∃ m < n, ∃ a, (repeatedInputs (!bad)).at m = some (.releaseQueued ep a) ∧
      ((repeatedArm merge bad).state n).native.pendingRelease = some (ep, a) ∧
      (timed ((repeatedArm merge bad).state (n + 1))).releaseActor = some a := by
  by_cases early : n < 29
  · exact repeatArmEarlyBegin merge bad n ep early begin
  let k := n - 29
  have split : n = 29 + k := by dsimp [k]; omega
  rw [split] at begin ⊢
  exact .inr (repeatArmLateBegin merge bad k ep begin)

private theorem repeatArmFits (merge : OpaqueMerge.State) (bad : Bool) :
    FitsInputs (repeatedArm merge bad) (repeatedInputs (!bad)) := by
  let r := repeatedArm merge bad
  let input := repeatedInputs (!bad)
  have sample (n : Nat) : ReleaseInputSample bad n (r.event n) (r.owner n) (r.senderEvent n) (input.at n) :=
    repeatedInputSample merge bad n
  unfold FitsInputs NativeInputsFit
  refine ⟨⟨fun n => (sample n).native, fun n => (sample n).nativeBack⟩, fun n => (sample n).ready,
    fun n => (sample n).stop, ?_, ?_, repeatArmBegin merge bad, fun n => (sample n).rawEnd,
    ?_, ?_, ?_, ?_, ?_, ?_, ?_, fun n => (sample n).dispatch,
    FairContinuation.sampleScriptDelivers (repeatTakesMandatory (!bad)),
    FairContinuation.sampleScriptListed, FairContinuation.sampleScriptOrdered, ?_⟩
  · intro n id connected
    obtain ⟨rfl, rfl, rfl⟩ := (sample n).connectedAt id connected
    exact ⟨14, by decide, rfl⟩
  · intro n ask answered
    exact ((sample n).noAnswer ask answered).elim
  · intro n id loss
    exact ((sample n).noLoss id loss).elim
  · intro n disconnect
    exact ((sample n).noDisconnect disconnect).elim
  · intro n _ _ author _
    exact ((sample n).noAgent author).elim
  · intro n req arrival
    obtain ⟨rfl, rfl⟩ := (sample n).arrivedAt req arrival
    cases bad <;> rfl
  · intro n req lost
    exact ((sample n).noReplyLoss req lost).elim
  · intro n req silent
    exact ((sample n).noSilence req silent).elim
  · intro n _ who _
    exact ((sample n).noController who).elim
  · cases bad <;> rfl

theorem repeatedReleaseArmsCausal (merge : OpaqueMerge.State) (bad : Bool) :
    CausalInputs (repeatedArm merge bad) (repeatedInputs (!bad)) := by
  refine ⟨repeatArmFits merge bad, ?_, ?_, ?_⟩
  · intro n id ready
    obtain ⟨rfl, rfl, rfl⟩ := (repeatedInputSample merge bad n).readyAt id ready
    exact ⟨12, by decide, key, rfl, rfl, rfl⟩
  · intro n item received
    exact ((repeatedInputSample merge bad n).noStop item received).elim
  · intro n req arrival
    obtain ⟨rfl, rfl⟩ := (repeatedInputSample merge bad n).acceptedAt req arrival
    cases bad <;> exact ⟨6, Nat.le_refl _, by intro impossible; cases impossible⟩

#print axioms repeatedReleaseArmsCausal

private theorem originalRoundTransport (merge : OpaqueMerge.State) (n : Nat) :
    transportView ((originalReleaseTail merge).state n) = transportView (repaused merge) := by
  have frozen (q : Nat) : transportView (originalRounds merge q) = transportView (repaused merge) := by
    induction q with
    | zero =>
      refine Prod.ext rfl (Prod.ext rfl ?_)
      funext request
      cases request <;> rfl
    | succ q ih =>
      refine Eq.trans ?_ ih
      refine Prod.ext rfl (Prod.ext rfl ?_)
      funext request
      cases request <;> rfl
  let q := n / 16
  let j := n % 16
  have bound : j < 16 := Nat.mod_lt _ (by decide)
  change transportView (originalRoundState merge q j) = _
  refine Eq.trans ?_ (frozen q)
  rcases j with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | j
  all_goals first | omega | (refine Prod.ext rfl (Prod.ext rfl ?_); funext req; cases req <;> rfl)

private theorem originalRoundEnvoy (merge : OpaqueMerge.State) : EnvoyService (originalReleaseTail merge) := by
  refine GrantMailbox.settledEnvoy _ ?_ ?_ ?_ ?_
  · intro n
    exact congrArg Prod.fst (originalRoundTransport merge n)
  · intro n
    exact congrArg (fun x => x.2.1) (originalRoundTransport merge n)
  · intro n request durable
    have same := congrArg (fun x => x.2.2 request) (originalRoundTransport merge n)
    change DurableReply ((originalReleaseTail merge).state n) request = DurableReply (repaused merge) request at same
    have copied : DurableReply ((repeatedRun merge).state 0) request ≠ none := by
      rw [same] at durable
      exact durable
    cases request with
    | work id => exact (durable (same.trans rfl)).elim
    | terminal id => exact (durable (same.trans rfl)).elim
    | parent p => exact (durable (same.trans rfl)).elim
    | grant id =>
      by_cases matchId : id = 3
      · subst id; intro impossible; cases impossible
      · have absent : DurableReply ((repeatedRun merge).state 0) (.grant id) = none := by
          change (put (fun _ : Nat => none) 3 (some (.committed ⟨0, 2⟩ : Admission.Reply)) id).map
            ReplyPayload.grant = none
          simp [put, matchId]
        exact (copied absent).elim
  · intro n request
    change put (put (fun _ : RequestRef => none) (.grant 3) (some ())) (.grant 3) none request = none
    by_cases exact : request = .grant 3 <;> simp [put, exact]

private theorem originalRoundRetrySender (merge : OpaqueMerge.State) (r : RequestRef) :
    SenderService (originalReleaseTail merge) (SenderOwner r) (.retry r) := by
  intro first recurs
  obtain ⟨n, _, t, move, _⟩ := recurs first (Nat.le_refl _)
  have found : settledGrantMail.expired r = some () := move.retryRequiresExpiration.2.2.2.1
  simp [settledGrantMail, GrantMailbox.received, put] at found

private theorem originalRoundDutyService (merge : OpaqueMerge.State) (duty : NativeDuties.Duty) (id : SessionId) :
    DutyService (originalReleaseTail merge) duty id := by
  intro start recurrent
  obtain ⟨m, _, ⟨⟨next, f, z, offered, _⟩, _⟩⟩ := recurrent start (Nat.le_refl _)
  cases offered
  obtain ⟨k, reader⟩ : ∃ k, (world ((originalReleaseTail merge).state m)).currentArchitect k id :=
    ⟨_, by assumption⟩
  exact (originalNoRoundReader merge m k id reader).elim

#print axioms originalRoundEnvoy
#print axioms originalRoundDutyService

private def recurrenceHandler : TimedFleet.Event → Prop
  | .send _ | .timeout _ | .retire _ | .finishRelease _ | .start .. => True
  | _ => False

private theorem dutyTimedShapes {event : NativeDuties.Event} {e : TimedFleet.Event}
    (seen : event.timedEvent = some e) :
    (∃ id attempt, e = .parentDelivered id attempt) ∨
    (∃ ask, e = .base (.engine (.engine (.answerAsk ask)))) ∨
    (∃ key : EscalationKey, e = .base (.engine (.engine (.basisRecorded key.issue)))) := by
  cases event with
  | delivery duty attempt =>
    cases duty with
    | parent id =>
      have h : some (.parentDelivered id attempt) = some e := seen
      exact .inl ⟨id, attempt, (Option.some.inj h).symm⟩
    | work | refusal =>
      have h : none = some e := seen
      cases h
  | answer ask owed =>
    have h : some (.base (.engine (.engine (.answerAsk ask)))) = some e := seen
    exact .inr (.inl ⟨ask, (Option.some.inj h).symm⟩)
  | check key subject value owed =>
    have h : some (.base (.engine (.engine (.basisRecorded key.issue)))) = some e := seen
    exact .inr (.inr ⟨key, (Option.some.inj h).symm⟩)
  | finalized | session =>
    have h : none = some e := seen
    cases h

private theorem recurrenceFleetLabel {label : RuleRunner.Event} {e : TimedFleet.Event}
    (tag : recurrenceHandler e) (captured : timedEvent label = some e) :
    label = .fleet e ∨ label = .gap (.fleet e) := by
  cases label <;> simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at captured
  case fleet =>
    subst e
    exact .inl rfl
  case gap g =>
    cases g <;> simp at captured
    subst e
    exact .inr rfl
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> simp at captured <;> (subst e; cases tag)
  case duties event =>
    change event.timedEvent = some e at captured
    rcases dutyTimedShapes captured with ⟨_, _, rfl⟩ | ⟨_, rfl⟩ | ⟨_, rfl⟩ <;> cases tag
  all_goals first | contradiction | (cases captured; simp [recurrenceHandler] at tag)

private theorem originalRecurringMove (merge : OpaqueMerge.State) (n : Nat)
    {p : Part} {label : RuleRunner.Event} {e : TimedFleet.Event} {t : RuleRunner.State}
    (tag : recurrenceHandler e) (captured : timedEvent label = some e)
    (move : RuleRunner.Step Original ((originalReleaseTail merge).state n) p label t) :
    TimedFleet.Step ((originalReleaseTail merge).state n).fleet p e t.fleet := by
  rcases recurrenceFleetLabel tag captured with rfl | rfl
  · cases move with
    | fleet actual _ _ _ _ _ _ => exact Audit.originalStep actual
    | admission actual _ _ _ _ _ _ =>
      cases actual with
      | native edge => exact edge
      | observed obs => cases obs <;> cases tag
      | _ => contradiction
    | parent actual _ _ _ _ _ =>
      rcases ParentCapacityControls.originalMoves actual with edge | ⟨rfl, obs⟩
      · exact edge
      · cases obs <;> cases tag
    | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  · have off : ((originalReleaseTail merge).state n).gap = none :=
      congrArg (fun view => view.2.1) (originalRoundTransport merge n)
    cases move <;> expose_names <;> rw [off] at tracked <;> cases tracked

private theorem originalTicketHandlerNeedsPending (s t : TimedFleet.State) {e : TimedFleet.Event} {p id}
    (route : e = .send id ∨ e = .timeout id ∨ e = .retire id)
    (move : TimedFleet.Step s p e t) : ∃ clock, s.pending id clock := by
  rcases route with rfl | rfl | rfl <;> cases move <;> exact ⟨_, by assumption⟩

private theorem originalTicketHandlers (merge : OpaqueMerge.State) {e : TimedFleet.Event} {id : Nat}
    (route : e = .send id ∨ e = .timeout id ∨ e = .retire id) :
    Services (originalReleaseTail merge) .daemon (fun label => timedEvent label = some e) := by
  intro n recurs
  let cut := n + 16 * (id + 1)
  obtain ⟨m, later, label, t, chosen, move, _⟩ := recurs cut (by dsimp [cut]; omega)
  have native : RuleRunner.Step Original ((originalReleaseTail merge).state m) .daemon label t := by
    simpa only [Runner.policy, originalReleaseTail, Nat.not_lt_zero, ite_false] using move
  have tag : recurrenceHandler e := by rcases route with rfl | rfl | rfl <;> trivial
  obtain ⟨clock, pending⟩ := originalTicketHandlerNeedsPending _ _ route
    (originalRecurringMove merge m tag chosen native)
  have gone : id < 4 + m / 16 := by dsimp [cut] at later; omega
  exact (originalNoLateTicket merge gone pending).elim

private theorem originalRoundSlot (merge : OpaqueMerge.State) (n : Nat) :
    (fleet ((originalReleaseTail merge).state n)).occupied = [CloseCleanup.reservation] := by
  let q := n / 16
  let phase := n % 16
  have known := (originalRoundSeries merge q).slots
  have bound : phase < 16 := Nat.mod_lt _ (by decide)
  change (fleet (originalRoundState merge q phase)).occupied = _
  rcases phase with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | phase
  all_goals first | exact known | omega

private theorem originalStartsForExactKey (merge : OpaqueMerge.State) (k : EscalationKey) :
    Services (originalReleaseTail merge) .daemon (fun label => ∃ id, timedEvent label = some (.start k id)) := by
  by_cases root : k = key
  · subst k
    exact originalStartsRecur merge
  intro n recurs
  obtain ⟨m, _, label, t, ⟨id, selected⟩, move, _⟩ := recurs n (Nat.le_refl _)
  have native : RuleRunner.Step Original ((originalReleaseTail merge).state m) .daemon label t := by
    simpa only [Runner.policy, originalReleaseTail, Nat.not_lt_zero, ite_false] using move
  have actual := originalRecurringMove merge m (e := .start k id) trivial selected native
  generalize t.fleet = next at actual
  cases actual
  cases ‹Fleet.Step _ _ _ _›
  have gate : (fleet ((originalReleaseTail merge).state m)).startsOpen ∧
      (fleet ((originalReleaseTail merge).state m)).hasAdmittedSlot k := by assumption
  obtain ⟨res, held, exactKey, _⟩ := gate.2
  rw [originalRoundSlot] at held
  obtain rfl := List.mem_singleton.mp held
  exact (root exactKey.symm).elim

private theorem originalFinishOnlyCurrent (merge : OpaqueMerge.State) (n ep : Nat)
    (active : (fleet ((originalReleaseTail merge).state n)).release = .active ep) : ep = 3 + n / 16 := by
  let q := n / 16
  let phase := n % 16
  have bound : phase < 16 := Nat.mod_lt _ (by decide)
  have frame := (originalRoundSeries merge q).pulse
  change (fleet (originalRoundState merge q phase)).release = .active ep at active
  rcases phase with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | phase
  all_goals first | omega | (exact Fleet.Release.active.inj (active.symm.trans frame.active)) | cases active

private theorem originalFinishOneEpisode (merge : OpaqueMerge.State) (ep : Nat) :
    Services (originalReleaseTail merge) .daemon (fun label => timedEvent label = some (.finishRelease ep)) := by
  intro n recurs
  let cut := n + 16 * ep
  obtain ⟨m, later, label, t, selected, move, _⟩ := recurs cut (by dsimp [cut]; omega)
  have native : RuleRunner.Step Original ((originalReleaseTail merge).state m) .daemon label t := by
    simpa only [Runner.policy, originalReleaseTail, Nat.not_lt_zero, ite_false] using move
  have actual := originalRecurringMove merge m (e := .finishRelease ep) trivial selected native
  have exactEpisode := originalFinishOnlyCurrent merge m ep (fleetCompletionRequiresEpisode actual)
  dsimp [cut] at later
  omega

#print axioms originalStartsForExactKey
#print axioms originalTicketHandlers
#print axioms originalFinishOneEpisode

private def fixedReleaseFleet (s : RuleRunner.State) : Fleet.State :=
  let f := fleet s
  let w := f.engine.world
  { f with
    release := .ready 0
    engine := { f.engine with
      retries := fun _ => none
      failures := fun _ => none
      world := { w with daemon := { w.daemon with attempts := fun _ => none, runtimeOutbox := fun _ => none } } } }

private theorem originalFixedFleet (merge : OpaqueMerge.State) (n : Nat) :
    fixedReleaseFleet ((originalReleaseTail merge).state n) = fixedReleaseFleet (originalRounds merge 0) := by
  have frozen (q : Nat) : fixedReleaseFleet (originalRounds merge q) = fixedReleaseFleet (originalRounds merge 0) := by
    induction q with
    | zero => rfl
    | succ q ih => exact ih
  let q := n / 16
  let phase := n % 16
  have bound : phase < 16 := Nat.mod_lt _ (by decide)
  change fixedReleaseFleet (originalRoundState merge q phase) = _
  refine Eq.trans ?_ (frozen q)
  rcases phase with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | phase
  all_goals first | rfl | omega

private theorem originalRoundNoParent (merge : OpaqueMerge.State) (n : Nat) (i : IssueId) :
    (world ((originalReleaseTail merge).state n)).dispatch.parents i = none := by
  have frame := congrArg (fun f => f.engine.world.dispatch.parents i) (originalFixedFleet merge n)
  change (world ((originalReleaseTail merge).state n)).dispatch.parents i =
    put (fun _ : IssueId => none) 0 none i at frame
  by_cases root : i = 0 <;> simpa [put, root] using frame

private theorem originalRoundNoWorkReady (merge : OpaqueMerge.State) (n : Nat) (duty : DispatchDuty) :
    ¬ duty.effect.ready (world ((originalReleaseTail merge).state n)) := by
  have agents : (world ((originalReleaseTail merge).state n)).agents = {} :=
    congrArg (fun f => f.engine.world.agents) (originalFixedFleet merge n)
  cases duty with
  | deliver id =>
    rintro ⟨_, _, found, _⟩
    rw [agents] at found
    cases found
  | commit i req =>
    rintro ⟨_, _, _, _, _, _, found, _⟩
    rw [agents] at found
    cases found

private theorem originalNoDaemonBase (merge : OpaqueMerge.State) (n : Nat) {e : Fleet.Action} {t}
    (move : Fleet.Step (fleet ((originalReleaseTail merge).state n)) .daemon e t)
    (guard : (timed ((originalReleaseTail merge).state n)).baseGuard e)
    (selected : otherDaemonTimed (.base e)) : False := by
  let s := (originalReleaseTail merge).state n
  have stable := originalFixedFleet merge n
  cases e <;> try simp at selected
  case admission action =>
    cases action <;> try simp at selected
    case reserve =>
      cases move
      cases ‹Admission.Step _ _ _ _›
      have tight : (fleet s).occupied.length < (fleet s).engine.capacity := by assumption
      have one : (fleet s).engine.capacity = 1 := congrArg (fun f => f.engine.capacity) stable
      change (fleet ((originalReleaseTail merge).state n)).occupied.length < (fleet s).engine.capacity at tight
      rw [originalRoundSlot, one] at tight
      exact (Nat.lt_irrefl 1) tight
    case release =>
      cases move
      cases ‹Admission.Step _ _ _ _›
      expose_names
      change r ∈ (fleet ((originalReleaseTail merge).state n)).occupied at held
      rw [originalRoundSlot] at held
      obtain rfl := List.mem_singleton.mp held
      rcases reason with ⟨why, denied⟩ | ⟨x, found, stale⟩
      · have grant : (fleet s).grantReplies 3 = some (.committed ⟨0, 2⟩) :=
          congrArg (fun f => f.grantReplies 3) stable
        cases grant.symm.trans denied
      · have known : (world s).dispatch.issues 0 = some issue :=
          congrArg (fun f => f.engine.world.dispatch.issues 0) stable
        have exactRow := Option.some.inj (known.symm.trans found)
        subst x
        simp [issue, Issue.key, CloseCleanup.reservation, CloseCleanup.root] at stale
  case work action =>
    cases action <;> try simp at selected
    cases move
    cases ‹WorkStep _ _ _ _›
    exact originalRoundNoWorkReady merge n _ (by assumption)
  case engine action =>
    cases action <;> try simp at selected
    case enqueue =>
      cases move
      cases ‹V7.Step _ _ _ _›
      all_goals
        expose_names
        have parent := ‹ParentDutyKey.current _ _›.1
        exact vacantAt (originalRoundNoParent merge n key.child.issue) parent
    case engine event =>
      cases event <;> try simp at selected
      case wakePersonWait i =>
        obtain ⟨_, _, _, waiting, _, _, _, _, _⟩ := guard
        have empty : (world s).daemon.personWaits i = none :=
          congrArg (fun f => f.engine.world.daemon.personWaits i) stable
        exact vacantAt empty waiting
      case nudgeArchitect =>
        cases move
        cases ‹V7.Step _ _ _ _›
        cases ‹Move _ _ _ _›
        expose_names
        exact (originalRoundAttemptPhases merge n attemptId _ live).2.2.1 rfl

private theorem originalNoDispatchBase (merge : OpaqueMerge.State) (n : Nat) {e : Fleet.Action} {t}
    (move : Fleet.Step (fleet ((originalReleaseTail merge).state n)) .dispatch e t)
    (selected : allDispatchTimed (.base e)) : False := by
  let s := (originalReleaseTail merge).state n
  have stable := originalFixedFleet merge n
  cases e <;> try simp at selected
  case admission action =>
    cases action <;> try simp at selected
    cases move
    cases ‹Admission.Step _ _ _ _›
    expose_names
    change (fleet s).grants id = some r at sent
    have grants : (fleet s).grants = put (fun _ => none) 3 (some CloseCleanup.reservation) :=
      congrArg (fun f => f.grants) stable
    rw [grants] at sent
    by_cases same : id = 3
    · subst id
      have reply : (fleet s).grantReplies 3 = some (.committed ⟨0, 2⟩) := congrArg (fun f => f.grantReplies 3) stable
      cases reply.symm.trans unanswered
    · simp [put, same] at sent
  case work action =>
    cases action <;> try simp at selected
    cases move
    cases ‹WorkStep _ _ _ _› <;> expose_names <;>
      exact vacantAt (congrArg (fun f => f.workRequests id) stable) sent
  case terminal action =>
    cases action <;> try simp at selected
    case answer id =>
      cases move
      cases ‹TerminalStep _ _ _ _› <;>
        exact vacantAt (congrArg (fun f => f.finalRequests id) stable) (by assumption)
  case engine action =>
    cases action <;> try simp at selected
    case engine event =>
      cases event <;> try simp at selected
      cases move
      cases ‹V7.Step _ _ _ _›
      cases ‹Move _ _ _ _›
      expose_names
      exact vacantAt (congrArg (fun f => f.engine.world.agents.personAskIntents id) stable) authored
    all_goals
      cases move
      cases ‹V7.Step _ _ _ _›
    case commitDuty =>
      expose_names
      exact vacantAt (congrArg (fun f => f.engine.pending key) stable) sent
    case refuseStaleDuty =>
      expose_names
      exact vacantAt (congrArg (fun f => f.engine.pending key) stable) sent
    case rearmDuty =>
      expose_names
      exact vacantAt (congrArg (fun f => f.engine.pending key) stable) sent
    case commitParentChoice =>
      expose_names
      exact vacantAt (congrArg (fun f => f.engine.parentChoices key) stable) sent
    case cancelParentChoice =>
      expose_names
      have empty : ((fleet s).engine.owed key).isSome = false := congrArg (fun f => (f.engine.owed key).isSome) stable
      exact Bool.noConfusion (empty.symm.trans received)
    case commitParentEffect =>
      expose_names
      exact vacantAt (congrArg (fun f => f.engine.decisions key) stable) decided
    case stopForChild =>
      expose_names
      exact vacantAt (congrArg (fun f => f.engine.parentChoices key) stable) sent

private theorem viewOfNativeCapture (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State)
    (keepsDuties : s.native.duties.captureFleet s.fleet f e = s.native.duties)
    (keepsWorkers : s.native.captureWorkerEnd s.fleet f e = s.native.workers) :
    repeatNativeView (capture s e f) = repeatNativeView s := by
  cases configured : s.native.limits <;>
    simp [repeatNativeView, capture, NativeState.captureFleet, NativeState.afterFleet, NativeDrain.State.afterFleet,
      configured, keepsDuties, keepsWorkers]

private theorem pulseFailureKeepsView {s : RuleRunner.State} {ep id} (frame : ActiveRetry s ep id) :
    repeatNativeView (failedPulse s id) = repeatNativeView s := by
  let before := elapsed s
  let after := failedPulse s id
  have starts : before.fleet.starts id = some (pulseTicket s) := frame.pending.1
  have notWorker : NativeDuties.failedWorker before.fleet after.fleet .timeout id = none := by
    simp [NativeDuties.failedWorker, starts, pulseTicket]
  have duty : before.native.duties.captureFleet before.fleet after.fleet (.timeout id) = before.native.duties := by
    simp [NativeDuties.State.captureFleet, NativeDuties.State.captureFailedWorker, notWorker]
  have worker : before.native.captureWorkerEnd before.fleet after.fleet (.timeout id) = before.native.workers := by
    unfold NativeState.captureWorkerEnd
    split <;> rfl
  exact (viewOfNativeCapture before (.timeout id) after.fleet duty worker).trans (repeatViewTick s)

private theorem pulseAllocationKeepsView (s : RuleRunner.State) (ep id : Nat) :
    repeatNativeView (pulseAllocated s ep id) = repeatNativeView (pulseGap s ep id) :=
  viewOfNativeCapture _ (.start key (id + 1)) _ rfl (by unfold NativeState.captureWorkerEnd; split <;> rfl)

private theorem pulseSendKeepsView (s : RuleRunner.State) (ep id : Nat) :
    repeatNativeView (pulseSent s ep id) = repeatNativeView (pulseAllocated s ep id) :=
  viewOfNativeCapture _ (.send (id + 1)) _ rfl (by unfold NativeState.captureWorkerEnd; split <;> rfl)

private theorem originalRoundNativeView (merge : OpaqueMerge.State) (n : Nat) :
    repeatNativeView ((originalReleaseTail merge).state n) = repeatNativeView (originalRounds merge 0) := by
  have frozen (q : Nat) : repeatNativeView (originalRounds merge q) = repeatNativeView (originalRounds merge 0) := by
    induction q with
    | zero => rfl
    | succ q ih =>
      let s := originalRounds merge q
      have series := originalRoundSeries merge q
      calc
        _ = repeatNativeView (pulseSent s (3 + q) (4 + q)) :=
          viewOfNativeCapture _ (.beginRelease (3 + q + 1)) _ rfl
            (by unfold NativeState.captureWorkerEnd; split <;> rfl)
        _ = repeatNativeView (pulseAllocated s (3 + q) (4 + q)) := pulseSendKeepsView _ _ _
        _ = repeatNativeView (pulseGap s (3 + q) (4 + q)) := pulseAllocationKeepsView _ _ _
        _ = repeatNativeView (lastPulseSample s (4 + q)) := repeatViewGap _ _
        _ = repeatNativeView (failedPulse s (4 + q)) := repeatViewTick _
        _ = repeatNativeView s := pulseFailureKeepsView series.pulse
        _ = _ := ih
  let q := n / 16
  let phase := n % 16
  have bound : phase < 16 := Nat.mod_lt _ (by decide)
  have failure := pulseFailureKeepsView (originalRoundSeries merge q).pulse
  change repeatNativeView (originalRoundState merge q phase) = _
  refine Eq.trans ?_ (frozen q)
  rcases phase with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | phase
  all_goals first | omega |
    (simp only [originalRoundState, pulseSendKeepsView, pulseAllocationKeepsView, pulseGap,
      lastPulseSample, repeatViewGap, repeatViewTick, repeatViewQueue, repeatViewEnd, failure])

private theorem originalNoDrainRecovery (merge : OpaqueMerge.State) (n : Nat) (i : IssueId) :
    let s := (originalReleaseTail merge).state n
    let ledger := s.native.drain.ledger s.fleet i
    (¬ NativeDrain.InDrain s.native.drain s.fleet i) ∧ ledger.process ≠ .crashed := by
  have absent : ((originalReleaseTail merge).state n).native.drain.control i = none :=
    congrArg (fun view => view.2.2.2.1 i) (originalRoundNativeView merge n)
  let s := (originalReleaseTail merge).state n
  have ground (row : Option Issue) :
      let c := (row.map fun x =>
        ({ phase := .active (NativeDrain.issueMode x), epoch := x.modeEpoch } : NativeDrain.Control)).getD {}
      (¬ ∃ old target, c.phase = .draining old target) ∧ c.process ≠ .crashed := by
    cases row <;> constructor
    all_goals first | (rintro ⟨_, _, no⟩; cases no) | (intro no; cases no)
  have controls := ground ((world s).dispatch.issues i)
  unfold NativeDrain.InDrain
  dsimp only [NativeDrain.State.ledger]
  rw [absent]
  exact ⟨fun possible => controls.1 possible.2, controls.2⟩

private theorem originalServiceImpossible (merge : OpaqueMerge.State) {part : Part}
    {select : RuleRunner.Event → Prop} (cut : Nat)
    (excluded : ∀ n ≥ cut, ∀ e t, select e →
      RuleRunner.Step Original ((originalReleaseTail merge).state n) part e t → False) :
    Services (originalReleaseTail merge) part select := by
  intro first recurs
  obtain ⟨m, later, e, t, selected, move, _⟩ := recurs (max first cut) (Nat.le_max_left ..)
  have actual : RuleRunner.Step Original ((originalReleaseTail merge).state m) part e t := by
    simpa only [Runner.policy, originalReleaseTail, Nat.not_lt_zero, ite_false] using move
  exact (excluded m (Nat.le_trans (Nat.le_max_right ..) later) e t selected actual).elim

private theorem retryIndexPast {n id : Nat} (elapsed : 16 * (id + 1) ≤ n) : id < 4 + n / 16 := by
  have divides := Nat.mod_add_div n 16
  have remainder := Nat.mod_lt n (by decide : 0 < 16)
  omega

private theorem originalNoExpiry (merge : OpaqueMerge.State) (id : SessionId) :
    Services (originalReleaseTail merge) .daemon (· = .queueExpired id) := by
  refine originalServiceImpossible merge (16 * (id + 1)) ?_
  intro n later _ t rfl move
  have elapsed : 16 * (id + 1) ≤ n := later
  cases move
  have gone := retryIndexPast elapsed
  exact originalNoLateTicket merge gone (by assumption)

private theorem originalNoWorker (merge : OpaqueMerge.State) (w : NativeWorker.Event) :
    Services (originalReleaseTail merge) .daemon (· = .workerClock w) := by
  refine originalServiceImpossible merge 0 ?_
  intro n _ _ t rfl move
  cases move
  cases ‹NativeWorker.Step _ _ _ _ _ .daemon _ _ _›
  all_goals
    have running : ∃ id k, (world ((originalReleaseTail merge).state n)).daemon.attempts id =
        some ⟨k, .worker, .running⟩ := ⟨_, _, by assumption⟩
    obtain ⟨id, k, found⟩ := running
    have role := (originalRoundAttemptPhases merge n id _ found).2.1
    cases role

private theorem originalNoOldRetire (merge : OpaqueMerge.State) (id : SessionId) :
    Services (originalReleaseTail merge) .daemon (· = .retireOlder id) := by
  refine originalServiceImpossible merge (16 * (id + 1)) ?_
  intro n later _ t rfl move
  have elapsed : 16 * (id + 1) ≤ n := later
  cases move
  expose_names
  have gone := retryIndexPast elapsed
  exact live ((originalRoundAttemptPhases merge n id _ found).2.2.2 gone)

private theorem originalNoSilentReplace (merge : OpaqueMerge.State) (owed : Nat) (id : SessionId) :
    Services (originalReleaseTail merge) .daemon (· = .replaceSilent owed id) := by
  refine originalServiceImpossible merge 0 ?_
  intro n _ _ t rfl move
  cases move
  exact originalNoRoundReader merge n _ id (by assumption)

private theorem originalNoRoundChoice (merge : OpaqueMerge.State) (k : EscalationKey) :
    Services (originalReleaseTail merge) .dispatch (fun e => ∃ owed, e = .openChoice k owed) := by
  refine originalServiceImpossible merge 0 ?_
  intro n _ e t selected move
  obtain ⟨owed, rfl⟩ := selected
  cases move
  have scope : NativeChoice.idleScope ((originalReleaseTail merge).state n).fleet k := by assumption
  obtain ⟨res, held, same, _⟩ := scope.2.1
  rw [originalRoundSlot] at held
  obtain rfl := List.mem_singleton.mp held
  have root : k = key := same.symm
  subst k
  have fixed := originalFixedFleet merge n
  have owed : (world ((originalReleaseTail merge).state n)).dispatch.obligations 30 = some ⟨key, 0, 1⟩ :=
    congrArg (fun f => f.engine.world.dispatch.obligations 30) fixed
  have undecided : (world ((originalReleaseTail merge).state n)).dispatch.decided 30 = none :=
    congrArg (fun f => f.engine.world.dispatch.decided 30) fixed
  exact scope.2.2.2.2 (.work 30) ⟨_, owed, rfl, undecided⟩

#print axioms originalNoDrainRecovery
#print axioms originalNoExpiry
#print axioms originalNoRoundChoice

private def originalRoutineTag (e : TimedFleet.Event) : Prop := otherDaemonTimed e ∨ allDispatchTimed e

private theorem routineFleetLabel {label : RuleRunner.Event} {e : TimedFleet.Event}
    (tag : originalRoutineTag e) (captured : timedEvent label = some e) :
    label = .fleet e ∨ label = .gap (.fleet e) := by
  cases label <;> simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at captured
  case fleet =>
    subst e
    exact .inl rfl
  case gap g =>
    cases g <;> simp at captured
    subst e
    exact .inr rfl
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> simp at captured <;>
      (subst e; simp [originalRoutineTag] at tag)
  case duties event =>
    change event.timedEvent = some e at captured
    rcases dutyTimedShapes captured with ⟨_, _, rfl⟩ | ⟨_, rfl⟩ | ⟨_, rfl⟩ <;>
      simp [originalRoutineTag] at tag
  all_goals first | contradiction | (cases captured; simp [originalRoutineTag] at tag)

private theorem originalRoutineMove (merge : OpaqueMerge.State) (n : Nat)
    {p : Part} {label : RuleRunner.Event} {e : TimedFleet.Event} {t : RuleRunner.State}
    (tag : originalRoutineTag e) (captured : timedEvent label = some e)
    (move : RuleRunner.Step Original ((originalReleaseTail merge).state n) p label t) :
    TimedFleet.Step ((originalReleaseTail merge).state n).fleet p e t.fleet := by
  rcases routineFleetLabel tag captured with rfl | rfl
  · cases move with
    | fleet actual _ _ _ _ _ _ => exact Audit.originalStep actual
    | admission actual _ _ _ _ _ _ =>
      cases actual with
      | native edge => exact edge
      | observed obs => cases obs <;> simp [originalRoutineTag] at tag
      | _ => contradiction
    | parent actual _ _ _ _ _ =>
      rcases ParentCapacityControls.originalMoves actual with edge | ⟨rfl, obs⟩
      · exact edge
      · cases obs <;> simp [originalRoutineTag] at tag
    | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  · have off : ((originalReleaseTail merge).state n).gap = none :=
      congrArg (fun view => view.2.1) (originalRoundTransport merge n)
    cases move <;> expose_names <;> rw [off] at tracked <;> cases tracked

private theorem originalNoWorkerIntent (merge : OpaqueMerge.State) (n : Nat) {k id t}
    (move : TimedFleet.Step ((originalReleaseTail merge).state n).fleet .daemon (.worker k id) t) : False := by
  cases move
  cases ‹Fleet.Step _ _ _ _›
  cases ‹V7.Step _ _ _ _›
  expose_names
  have stable := originalFixedFleet merge n
  exact vacantAt (congrArg (fun f => f.engine.world.dispatch.work k.issue request) stable) committed

private theorem originalTimedDaemon (merge : OpaqueMerge.State) (e : TimedFleet.Event) (tag : DaemonHandler e) :
    Services (originalReleaseTail merge) .daemon (fun label => timedEvent label = some e) := by
  cases e <;> try simp at tag
  case send id => exact originalTicketHandlers merge (.inl rfl)
  case timeout id => exact originalTicketHandlers merge (.inr (.inl rfl))
  case retire id => exact originalTicketHandlers merge (.inr (.inr rfl))
  case finishRelease ep => exact originalFinishOneEpisode merge ep
  case worker k id =>
    refine originalServiceImpossible merge 0 ?_
    intro n _ label t selected move
    exact originalNoWorkerIntent merge n (originalRoutineMove merge n (.inl (.inl ⟨trivial, by intro ep impossible; cases impossible⟩))
      selected move)
  case base action =>
    refine originalServiceImpossible merge 0 ?_
    intro n _ label t selected move
    have routine : otherDaemonTimed (.base action) := .inl ⟨tag, by intro ep impossible; cases impossible⟩
    have native := originalRoutineMove merge n (.inl routine) selected move
    generalize t.fleet = next at native
    cases native
    exact originalNoDaemonBase merge n (by assumption) (by assumption) routine

private theorem originalTimedEnqueue (merge : OpaqueMerge.State) (duty : DispatchDuty) :
    Services (originalReleaseTail merge) .daemon
      (fun label => ∃ id, timedEvent label = some (.base (.work (.enqueue id duty)))) := by
  refine originalServiceImpossible merge 0 ?_
  rintro n _ label t ⟨id, selected⟩ move
  have routine : otherDaemonTimed (.base (.work (.enqueue id duty))) := .inr trivial
  have native := originalRoutineMove merge n (.inl routine) selected move
  generalize t.fleet = next at native
  cases native
  exact originalNoDaemonBase merge n (by assumption) (by assumption) routine

private theorem originalTimedDispatch (merge : OpaqueMerge.State) (e : TimedFleet.Event) (tag : allDispatchTimed e) :
    Services (originalReleaseTail merge) .dispatch (fun label => timedEvent label = some e) := by
  refine originalServiceImpossible merge 0 ?_
  intro n _ label t selected move
  have native := originalRoutineMove merge n (.inr tag) selected move
  generalize t.fleet = next at native
  cases native
  exact originalNoDispatchBase merge n (by assumption) tag

private theorem originalNoGapSelected (merge : OpaqueMerge.State) (id : SessionId) :
    Services (originalReleaseTail merge) .daemon (· = .gap (.endObsolete id)) := by
  refine originalServiceImpossible merge 0 ?_
  intro n _ _ t rfl move
  cases move
  expose_names
  have off : ((originalReleaseTail merge).state n).gap = none :=
    congrArg (fun v => v.2.1) (originalRoundTransport merge n)
  rw [off] at tracked
  cases tracked

private theorem originalNoRequestRetry (merge : OpaqueMerge.State) (id : Nat) :
    Services (originalReleaseTail merge) .daemon (· = .request (.retry id)) := by
  refine originalServiceImpossible merge 0 ?_
  intro n _ _ t rfl move
  cases move
  expose_names
  have off : ((originalReleaseTail merge).state n).request = none :=
    congrArg Prod.fst (originalRoundTransport merge n)
  rw [off] at tracked
  cases tracked

private theorem originalNoDrainCancel (merge : OpaqueMerge.State) (i : IssueId) (id : SessionId) :
    Services (originalReleaseTail merge) .daemon (· = .drain (.cancelStart i id)) := by
  refine originalServiceImpossible merge 0 ?_
  intro n _ _ t rfl move
  cases move
  cases ‹NativeDrain.Step _ _ .daemon (.cancelStart _ _) _ _›
  exact (originalNoDrainRecovery merge n i).1 (by assumption)

private theorem originalNoDrainAuthorize (merge : OpaqueMerge.State) (i : IssueId) (id : SessionId) :
    Services (originalReleaseTail merge) .dispatch (· = .drain (.authorizeStartCancellation i id)) := by
  refine originalServiceImpossible merge 0 ?_
  intro n _ _ t rfl move
  cases move
  cases ‹NativeDrain.Step _ _ .dispatch (.authorizeStartCancellation _ _) _ _›
  exact (originalNoDrainRecovery merge n i).1 (by assumption)

private theorem originalNoDrainBoot (merge : OpaqueMerge.State) (i : IssueId) :
    Services (originalReleaseTail merge) .dispatch (· = .drain (.boot i)) := by
  refine originalServiceImpossible merge 0 ?_
  intro n _ _ t rfl move
  cases move
  cases ‹NativeDrain.Step _ _ .dispatch (.boot _) _ _›
  exact (originalNoDrainRecovery merge n i).2 (by assumption)

private theorem originalNoSessionSource (merge : OpaqueMerge.State) (id seq : Nat) :
    Services (originalReleaseTail merge) .dispatch (fun e => ∃ owed, e = .duties (.session id seq owed)) := by
  refine originalServiceImpossible merge 0 ?_
  intro n _ e t selected move
  obtain ⟨owed, rfl⟩ := selected
  cases move
  cases ‹NativeDuties.Step _ _ _ .dispatch (.session _ _ _) _ _ _›
  exact vacantAt (congrArg (fun view => view.2.1.failures id) (originalRoundNativeView merge n)) (by assumption)

private theorem originalNoWorkerSource (merge : OpaqueMerge.State) (id since : Nat) :
    Services (originalReleaseTail merge) .dispatch (fun e => ∃ owed, e = .workerDueSource (.commit id since owed)) := by
  refine originalServiceImpossible merge 0 ?_
  intro n _ e t selected move
  obtain ⟨owed, rfl⟩ := selected
  cases move
  cases ‹WorkerDueSource.Step _ _ _ .dispatch _ _ _›
  exact vacantAt (congrArg (fun view => view.1.due (id, since)) (originalRoundNativeView merge n)) (by assumption)

private theorem originalNoFinalizedSource (merge : OpaqueMerge.State)
    (key : NativeFinalization.DeliveryKey) (result : NativeFinalization.Result) :
    Services (originalReleaseTail merge) .dispatch (fun e => ∃ owed, e = .duties (.finalized key result owed)) := by
  refine originalServiceImpossible merge 0 ?_
  intro n _ e t selected move
  obtain ⟨owed, rfl⟩ := selected
  have absent : ((originalReleaseTail merge).state n).native.finalization.outcomes key = none :=
    congrArg (fun view => view.2.2.1.outcomes key) (originalRoundNativeView merge n)
  cases move <;> try contradiction
  all_goals
    cases ‹NativeDuties.Step _ _ _ .dispatch (.finalized _ _ _) _ _ _›
    cases ‹NativeFinalization.Step _ _ .dispatch (.record _ _) _ _›
    exact vacantAt absent (by assumption)

private theorem originalNoFinalizationPublish (merge : OpaqueMerge.State)
    (key : NativeFinalization.DeliveryKey) (result : NativeFinalization.Result) :
    Services (originalReleaseTail merge) .dispatch (· = .finalization (.publish key result)) := by
  refine originalServiceImpossible merge 0 ?_
  intro n _ _ t rfl move
  cases move
  cases ‹NativeFinalization.StepWith _ _ _ .dispatch _ _ _›
  exact vacantAt (congrArg (fun view => view.2.2.1.recorded key) (originalRoundNativeView merge n)) (by assumption)

private theorem originalTailDetached (merge : OpaqueMerge.State) (n : Nat) :
    ((originalReleaseTail merge).state n).modeIssue = none := by
  let q := n / 16
  let phase := n % 16
  have bound : phase < 16 := Nat.mod_lt _ (by decide)
  have detached := (originalRoundSeries merge q).pulse.detached
  change (originalRoundState merge q phase).modeIssue = none
  rcases phase with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | phase
  all_goals first | exact detached | omega

private theorem originalTailSavedReady (merge : OpaqueMerge.State) (n id : Nat) :
    ((originalReleaseTail merge).state n).native.savedReady id = none := by
  let q := n / 16
  let phase := n % 16
  let s := originalRounds merge q
  let g := pulseGap s (3 + q) (4 + q)
  let a := pulseAllocated s (3 + q) (4 + q)
  let fired := pulseSent s (3 + q) (4 + q)
  let failed := failedPulse s (4 + q)
  let sample := lastPulseSample s (4 + q)
  have starts := (originalRoundSeries merge q).pulse.noSavedReady id
  have tick (x : RuleRunner.State) : (elapsed x).native.savedReady id = x.native.savedReady id :=
    congrArg (fun table => table id) (captureKeepsSavedReady _ _ _ _)
  have timeout : failed.native.savedReady id = (elapsed s).native.savedReady id :=
    congrArg (fun table => table id) (captureKeepsSavedReady _ _ _ _)
  have after : sample.native.savedReady id = none := (tick failed).trans (timeout.trans ((tick s).trans starts))
  have endFrame : (ended sample (3 + q)).native.savedReady id = none :=
    (congrArg (fun table => table id) (endedKeepsSavedReady sample (3 + q))).trans after
  have gapFrame : g.native.savedReady id = none :=
    (congrArg (fun table => table id) (gapKeepsSavedReady sample (3 + q))).trans after
  have allocateFrame : a.native.savedReady id = none :=
    (congrArg (fun table => table id) (captureKeepsSavedReady _ _ _ _)).trans gapFrame
  have sendFrame : fired.native.savedReady id = none :=
    (congrArg (fun table => table id) (captureKeepsSavedReady _ _ _ _)).trans allocateFrame
  have bound : phase < 16 := Nat.mod_lt _ (by decide)
  change (originalRoundState merge q phase).native.savedReady id = none
  rcases phase with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | phase
  all_goals
    first
    | exact starts
    | exact (tick s).trans starts
    | exact timeout.trans ((tick s).trans starts)
    | exact after
    | exact endFrame
    | exact gapFrame
    | exact allocateFrame
    | exact sendFrame
    | omega

private theorem originalTailNoDecision (merge : OpaqueMerge.State) (n id : Nat) :
    (world ((originalReleaseTail merge).state n)).agents.decisions id = none :=
  congrArg (fun f => f.engine.world.agents.decisions id) (originalFixedFleet merge n)

private theorem originalReleaseTailTemporal (merge : OpaqueMerge.State) : Temporal (originalReleaseTail merge) := by
  have ready := ReleaseQuietServices.savedReady (r := originalReleaseTail merge) (originalTailSavedReady merge)
  have carriedNudge := ReleaseQuietServices.carriedWorkerNudge (r := originalReleaseTail merge)
    (fun n id => congrArg (fun view => view.2.2.2.2 id) (originalRoundNativeView merge n))
  have quietDispatch := ReleaseQuietServices.dispatch (r := originalReleaseTail merge) (originalTailDetached merge 0)
    (originalTailDetached merge)
    (fun n id => congrArg (fun view => view.2.2.2.1 id) (originalRoundNativeView merge n))
    (originalTailNoDecision merge)
  refine ⟨?_, ?_, originalRoundEnvoy merge, originalRoundClockRuns merge, originalRoundOperator merge⟩
  · exact ⟨originalTimedDaemon merge, originalStartsForExactKey merge, originalNoGapSelected merge,
      originalNoRequestRetry merge, originalRoundRetrySender merge, originalNoExpiry merge,
      fun id since => originalNoWorker merge (.due id since), fun id => originalNoWorker merge (.exhaust id),
      originalNoSilentReplace merge, fun id => originalRoundDutyService merge (.work id),
      fun id => originalRoundDutyService merge (.refusal id), originalTimedEnqueue merge,
      fun k => originalRoundDutyService merge (.parent k), originalNoDrainCancel merge, originalNoOldRetire merge,
      ready.1, ready.2, carriedNudge⟩
  · refine ⟨fun e h => originalTimedDispatch merge e (.inl h), fun id => originalTimedDispatch merge _ (.inr trivial),
      originalNoSessionSource merge, originalNoWorkerSource merge, originalNoFinalizedSource merge,
      originalNoFinalizationPublish merge, originalNoDrainBoot merge, ?_, originalNoRoundChoice merge,
      originalNoDrainAuthorize merge, quietDispatch.1, quietDispatch.2.1, quietDispatch.2.2⟩
    intro issue attached
    have detached := originalTailDetached merge 0
    rw [detached] at attached
    cases attached

private theorem originalRepeatedTemporal (merge : OpaqueMerge.State) : Temporal (originalRepeatedRun merge) :=
  (originalReleasePrefix merge).temporalJoin (originalReleaseTail merge) rfl rfl rfl
    (originalPrefixCarry merge) (originalReleaseTailTemporal merge)

#print axioms originalRepeatedTemporal

private theorem originalRoundKeepsInitialTicket (merge : OpaqueMerge.State) (q : Nat) :
    (originalRounds merge q).fleet.starts 3 = some ticket := by
  induction q with
  | zero => rfl
  | succ q prior =>
    let s := originalRounds merge q
    let later := pulseGap s (3 + q) (4 + q)
    change put later.fleet.starts (4 + q + 1) (some (ReleaseRetry.startTicket later key)) 3 = some ticket
    have other : 3 ≠ 4 + q + 1 := by omega
    rw [put, ite_eq_right other]
    exact prior

private theorem originalTailKeepsInitialTicket (merge : OpaqueMerge.State) (n : Nat) :
    ((originalReleaseTail merge).state n).fleet.starts 3 = some ticket := by
  let q := n / 16
  let phase := n % 16
  have bound : phase < 16 := Nat.mod_lt _ (by decide)
  have previous := originalRoundKeepsInitialTicket merge q
  have newest := originalRoundKeepsInitialTicket merge (q + 1)
  change (originalRoundState merge q phase).fleet.starts 3 = some ticket
  rcases phase with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | phase
  all_goals first | exact previous | exact newest | omega

private theorem originalInitialTicketOrigin (merge : OpaqueMerge.State) {n : Nat} {c : StartClock}
    (written : StartWritten (originalRepeatedRun merge) n 3 c) : n = 4 := by
  by_cases early : n < 29
  · have missing := written.1
    have allocated := written.2.1
    release_indices n
    all_goals first
      | rfl
      | omega
      | (exfalso; change (none : Option StartClock) = some c at allocated; cases allocated)
      | (exfalso; change some ticket = none at missing; cases missing)
  · let k := n - 29
    have split : n = 29 + k := by dsimp [k]; omega
    have atTail : (originalRepeatedRun merge).state (29 + k) = (originalReleaseTail merge).state k :=
      (originalReleasePrefix merge).joinStateAtTail (originalReleaseTail merge) rfl rfl rfl k
    have missing := written.1
    rw [split, atTail, originalTailKeepsInitialTicket] at missing
    cases missing

private theorem originalInitialTicketMode (merge : OpaqueMerge.State) :
    (project (originalRepeatedRun merge) (repeatedInputs true)).attemptMode 3 = 0 := by
  let r := originalRepeatedRun merge
  let observed := fun epoch => ∃ n c x, StartWritten r n 3 c ∧
    (world (r.state n)).dispatch.issues c.key.issue = some x ∧ x.modeEpoch = epoch
  classical
  change (if h : ∃ epoch, observed epoch then some (Classical.choose h) else none).getD 0 = 0
  split
  · rename_i origins
    obtain ⟨n, candidate, row, written, found, stamp⟩ := Classical.choose_spec origins
    have origin := originalInitialTicketOrigin merge written
    subst n
    have registered := written.2.1
    change some ticket = some candidate at registered
    have exactTicket := Option.some.inj registered
    subst candidate
    change some issue = some row at found
    have exactIssue := Option.some.inj found
    subst row
    exact stamp.symm
  · rfl

private theorem originalInitialTicketOwed (merge : OpaqueMerge.State) :
    ¬ StartNoLongerOwed (originalRepeatedRun merge) (project (originalRepeatedRun merge) (repeatedInputs true)) 12 3 key := by
  rintro (notCurrent | ⟨row, found, badMode⟩ | ⟨i, cancelled⟩)
  · exact notCurrent ⟨issue, rfl, rfl, .inl rfl⟩
  · change some issue = some row at found
    have same := Option.some.inj found
    subst row
    exact badMode (originalInitialTicketMode merge).symm
  · cases cancelled

private theorem recurrentArmsShared (merge : OpaqueMerge.State) :
    (∀ m ≤ 11, (originalRepeatedRun merge).state m = (mutantRepeatedRun merge).state m ∧
      (originalRepeatedRun merge).sender m = (mutantRepeatedRun merge).sender m) ∧
    (∀ m < 11, (originalRepeatedRun merge).owner m = (mutantRepeatedRun merge).owner m ∧
      (originalRepeatedRun merge).event m = (mutantRepeatedRun merge).event m ∧
      (originalRepeatedRun merge).senderEvent m = (mutantRepeatedRun merge).senderEvent m) := by
  let gp := originalReleasePrefix merge
  let bp := repeatBootPrefix merge
  let gt := originalReleaseTail merge
  let bt := paddedRepeatedRun merge
  constructor
  · intro m before
    obtain ⟨g, gMail⟩ := (gp.joinBefore gt rfl rfl rfl).1 m (by omega)
    obtain ⟨b, bMail⟩ := (bp.joinBefore bt rfl rfl rfl).1 m (by omega)
    have same : (gp.state m) = (bp.state m) := by
      change originalReleasePrefixState merge m = releasePrefixState merge m
      have atCommon : m ≤ 12 := by omega
      simp only [originalReleasePrefixState, atCommon, ite_true]
    exact ⟨g.trans (same.trans b.symm), gMail.trans bMail.symm⟩
  · intro m before
    obtain ⟨gOwner, g, gWire⟩ := (gp.joinBefore gt rfl rfl rfl).2 m (by omega)
    obtain ⟨bOwner, b, bWire⟩ := (bp.joinBefore bt rfl rfl rfl).2 m (by omega)
    have same : gp.event m = bp.event m := by
      change originalReleasePrefixEvent m = releasePrefixEvent m
      have atCommon : m < 12 := by omega
      simp only [originalReleasePrefixEvent, atCommon, ite_true]
    have owner : gp.owner m = bp.owner m := by
      change originalReleasePrefixOwner m = releasePrefixOwner m
      have notChoice : m ≠ 16 := by omega
      simp only [originalReleasePrefixOwner, notChoice, ite_false]
    exact ⟨gOwner.trans (owner.trans bOwner.symm), g.trans (same.trans b.symm), gWire.trans bWire.symm⟩

private theorem repeatedArmsBoot (merge : OpaqueMerge.State) (bad : Bool) : Boots (repeatedArm merge bad) := by
  cases bad <;> exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ impossible; cases impossible),
    (by intro _ impossible; cases impossible), rfl, rfl⟩

theorem repeatedReleaseOfOriginal (original : CertifiedOriginal Temporal ReleaseProgress) :
    r12_13_repeatedRelease skipsDrain := by
  let g := originalRepeatedRun finiteMerge
  let b := mutantRepeatedRun finiteMerge
  let i := repeatedInputs true
  let j := repeatedInputs false
  have goodBoot : Boots g := repeatedArmsBoot finiteMerge false
  have badBoot : Boots b := repeatedArmsBoot finiteMerge true
  have goodCausal : CausalInputs g i := repeatedReleaseArmsCausal finiteMerge false
  have badCausal : CausalInputs b j := repeatedReleaseArmsCausal finiteMerge true
  have goodFair : Temporal g := originalRepeatedTemporal finiteMerge
  have badFair : Temporal b := mutantRepeatedTemporal finiteMerge
  obtain ⟨states, events⟩ := recurrentArmsShared finiteMerge
  refine ⟨undrainedFault, original, g, b, i, j, 11, finiteProbe,
    goodBoot, badBoot, goodCausal, badCausal, rfl, repeatedMatches, repeatedCausalArrivals finiteMerge,
    states, events, goodFair, badFair,
    ⟨rfl, ⟨rfl, rfl, rfl, rfl⟩, originalInitialTicketOwed finiteMerge, fun k _ => originalFinishesRepeatedly finiteMerge k⟩,
    ⟨rfl, ⟨rfl, rfl, rfl, rfl⟩, (paddedTicketStaysOwed finiteMerge 12 (by decide)).2,
      fun k _ => mutantFinishesRepeatedly finiteMerge k⟩,
    ?_, fun m later => paddedTicketStaysOwed finiteMerge m (by omega),
    original g i goodBoot goodCausal goodFair, mutantRepeatedRefutes finiteMerge⟩
  exact ⟨12, by decide, ⟨rfl, rfl, rfl⟩, fun k after before => by
    have sample : k = 12 := by omega
    subst k
    rfl⟩

#print axioms repeatedReleaseOfOriginal

end Engine.V7.Contracts.Proofs.R12a2
