import Engine.NativeDrainControls
import Engine.Proofs.R12a2.Effects
import Engine.Proofs.R12a2.GrantMailbox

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
  have normal {s : RuleRunner.State} {e : RuleRunner.Event} (quiet : s.native.pendingInput = none) :
      RuleRunner.NativeUrgency.permits skipsDrain s e :=
    .inr (.inl (by simp [Rules.allowsNormal, quiet]))
  have cases5 : j = 0 ∨ j = 1 ∨ j = 2 ∨ j = 3 ∨ j = 4 := by omega
  rcases cases5 with rfl | rfl | rfl | rfl | rfl
  · exact ⟨elapsedStep pending, rfl, normal pending.unbuffered⟩
  · exact ⟨queueStep after, rfl, normal after.unbuffered⟩
  · exact ⟨endInputStep _ _, rfl, normal after.unbuffered⟩
  · exact ⟨finishStep after, rfl, normal ingressQuiet⟩
  · exact ⟨pauseStep after, rfl, normal gapQuiet⟩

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
    rw [Rules.permitsNativeFleet, configured] at permits
    exact permits.2.1
  have gate {next : TimedFleet.State} (native : TimedFleet.Step s.fleet part (.send id) next) :
      (fleet s).startsOpen := by
    cases native
    cases ‹Fleet.Step _ _ _ _›
    exact ‹(fleet s).startsOpen›
  rcases closed with notOpen | ⟨ep, queued⟩
  · cases move with
    | fleet actual _ _ _ _ _ _ => cases actual; exact notOpen (gate (by assumption))
    | admission actual _ _ _ _ _ _ =>
      cases actual with
      | native edge => exact notOpen (gate edge)
      | observed external => cases external
    | parent actual _ _ _ _ _ =>
      cases actual with
      | native edge _ => exact notOpen (gate edge)
      | observed external => cases external
  · cases move <;> exact Option.noConfusion (queued.symm.trans (allowed (by assumption)))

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
  case gap event =>
    cases event <;> simp at selected
    subst_vars
    exact (fences.2 _ _ _ actual).elim
  case dutyInput => cases ‹NativeDuties.Duty› <;> simp at selected
  case duties => cases ‹NativeDuties.Event› <;> simp at selected

#print axioms repeatedReleaseFencesSend

/-- The exact mutant suffix has infinitely many matching completions and
real clock progress. The full control still requires sender and handler
service and a same-script original from a common prefix. -/
theorem repeatedReleaseClockAndInputs (merge : OpaqueMerge.State) :
    ∃ r : Runner skipsDrain, r.state 0 = repaused merge ∧ ClockRuns r ∧ ReleaseOperatorService r ∧
      (∀ n, PendingStart (r.state n) 3 ticket) ∧
      ∀ k, ∃ m ≥ k, ∃ episode, Seen r m (.finishRelease episode) := by
  refine ⟨repeatedRun merge, rfl, ?_, ?_, ?_, ?_⟩
  · intro n deadline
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
  · intro n episode active noEnd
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

#print axioms repeatedReleaseClockAndInputs

#print axioms configuredRepeatedReleaseRounds

#print axioms configuredUndrainedReleaseFork

end Engine.V7.Contracts.Proofs.R12a2
