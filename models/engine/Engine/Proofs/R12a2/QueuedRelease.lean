import Engine.NativeDrainControls
import Engine.Proofs.R12a2.Effects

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
private def sent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := reopened merge
  let f := s.fleet
  let w := f.fleet.engine.world
  let w := { w with daemon := { w.daemon with runtimeOutbox := put w.daemon.runtimeOutbox 3 (some key) } }
  let next := { f.fleet with engine := { f.fleet.engine with world := w } }
  capture s (.send 3) { f with fleet := next, sent := put f.sent 3 (some ()) }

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
  let s := reopened merge
  let t := (sent merge).fleet
  have move : TimedFleet.Step s.fleet .daemon (.send 3) t :=
    .send _ _ ticket _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 3 pending issue rfl rfl rfl rfl) rfl) trivial ⟨1, rfl⟩)
  refine .fleet _ (.native move) (by intro _ impossible; cases impossible) rfl (.inl rfl) (.inl rfl)
    ⟨trivial, trivial, ?_⟩ ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · intro attempt found
    have eq : pending = attempt := Option.some.inj found
    subst attempt
    exact ⟨Or.inl ⟨issue, rfl, rfl, Or.inl rfl⟩, Rules.permitsEpochZero _ _ _ rfl⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    by_cases same : id = 3
    · subst id
      by_cases atIssue : i = 0
      · subst i
        have exact : (⟨3, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
        subst effect
        exact ⟨rfl, rfl, issue, rfl, (by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
      · change (match (NativeDrain.world s.fleet).daemon.attempts 3,
            (s.native.drain.rows i).effects (.start, 3) with
          | some a, some intent => if a.key.issue = i ∧ t.sent 3 = some () then
              some { intent with kind := .executionGrant } else none
          | _, _ => none) = some effect at captured
        have prior : (NativeDrain.world s.fleet).daemon.attempts 3 = some pending := rfl
        rw [prior] at captured
        cases row : (s.native.drain.rows i).effects (.start, 3) with
        | none => rw [row] at captured; cases captured
        | some intent =>
          rw [row] at captured
          change (if 0 = i ∧ t.sent 3 = some () then some { intent with kind := .executionGrant }
            else none) = some effect at captured
          rw [ite_eq_right (fun h => atIssue h.1.symm)] at captured
          cases captured
    · simp [NativeDrain.captureQueue, same] at captured
  · rintro i ⟨kind, id⟩ recorded
    cases kind <;> try cases recorded
    have atId : id = 3 := by
      by_cases same : id = 3
      · exact same
      · simp [NativeDrain.captureCommit, Ne.symm same] at recorded
    subst id
    have atIssue : i = 0 := by
      have prior : (NativeDrain.world s.fleet).daemon.attempts 3 = some pending := rfl
      change (decide (3 = 3 ∧ t.sent 3 = some ()) &&
        ((NativeDrain.world s.fleet).daemon.attempts 3).any
          (fun a => decide (a.key.issue = i ∧ (NativeDrain.world t).daemon.runtimeOutbox 3 = some a.key))) =
        true at recorded
      rw [prior] at recorded
      change decide (0 = i ∧ (NativeDrain.world t).daemon.runtimeOutbox 3 = some key) = true at recorded
      exact (of_decide_eq_true recorded).1.symm
    subst i
    refine ⟨?_, fun _ => rfl⟩
    intro effect captured
    have exact : (⟨3, .start, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
    subst effect
    exact ⟨issue, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩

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
    rw [Rules.permitsNativeFleet, cfg]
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
  · rw [Rules.permitsNativeFleet, cfg]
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
  · rw [Rules.permitsNativeFleet, h.limits]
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

#print axioms configuredRepeatedReleaseRounds

#print axioms configuredUndrainedReleaseFork

end Engine.V7.Contracts.Proofs.R12a2
