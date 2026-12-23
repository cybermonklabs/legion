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
    (releaseOnly : e = .beginRelease 1 ∨ e = .finishRelease 1 ∨ e = .beginRelease 2)
    (same : (NativeDrain.world t).dispatch = (world s).dispatch) :
    s.native.drain.permitsFleet s.fleet e t .original := by
  refine ⟨fun i x found => ⟨x, (congrArg (fun d : Dispatch => d.issues i) same).trans found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ impossible
    rcases releaseOnly with rfl | rfl | rfl <;> cases kind <;> cases impossible
  · rintro _ ⟨kind, _⟩ impossible
    rcases releaseOnly with rfl | rfl | rfl <;> cases kind <;> cases impossible

private theorem beginFirst (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (starting merge) .daemon (.fleet (.beginRelease 1)) (paused merge) :=
  .fleet _ (.native (.beginRelease _ 1 actor _ (Or.inr (Or.inl rfl)) (.releaseBegan _ 0 1 rfl (by decide))))
    (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, .inl ⟨rfl, .inl (by decide)⟩⟩ (releaseFrame (.inl rfl) rfl)
private theorem finishFirst (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (finishing merge) .daemon (.fleet (.finishRelease 1)) (reopened merge) :=
  .fleet _ (.native (.finishRelease _ 1 actor _ rfl (.releaseFinished _ 1 rfl)))
    (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, rfl⟩ (releaseFrame (.inr (.inl rfl)) rfl)
private theorem beginSecond (merge : OpaqueMerge.State) :
    RuleRunner.Step skipsDrain (reopened merge) .daemon (.fleet (.beginRelease 2)) (repaused merge) :=
  .fleet _ (.skipsReleaseDrain _ 2 actor _ rfl (.releaseBegan _ 1 2 rfl (by decide)))
    (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, .inr ⟨actor, rfl, rfl⟩⟩ (releaseFrame (.inr (.inr rfl)) rfl)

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

#print axioms configuredUndrainedReleaseFork

end Engine.V7.Contracts.Proofs.R12a2
