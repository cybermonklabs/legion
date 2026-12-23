import Engine.Proofs.R12b2.Cascade
import Engine.Proofs.R12b2.WorkReplay
import Engine.Proofs.R12b2.WorkStop

namespace Engine.V7.Proofs.R12b2.ArchitectSilence

open Engine.V6 Contracts TimedFleet Contracts.FairContinuation
open RuleRunner (grantLaunchState)

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
def owed : OwedRecord := ⟨key, 0, 1⟩
def nudgeLabel : TimedFleet.Event := .base (.engine (.engine (.nudgeArchitect 9)))
def silentRules : Rules := { fleet := .dropsSilentReplacement }

private theorem noChoiceWithoutAuthority {f : TimedFleet.State}
    (missing : (NativeChoice.world f).daemon.architectAuthority key = none) : ¬ NativeChoice.ready f key := by
  rintro ⟨_, attempt, current, _⟩
  rw [missing] at current
  cases current

private theorem captureNoChoice (choice : NativeChoice.State) (before after : TimedFleet.State)
    (noneBefore : ∀ at_, ¬ choice.candidate key at_) (inactive : ¬ NativeChoice.ready after key) :
    ∀ at_, ¬ (choice.capture before after).candidate key at_ := by
  rintro at_ (⟨known, _⟩ | ⟨ready, _⟩)
  · exact noneBefore at_ known
  · exact inactive ready

private theorem noChoiceBeforeReady (merge : OpaqueMerge.State) :
    ∀ at_, ¬ (grantLaunchState merge 6).native.choice.candidate key at_ := by
  have zero : ∀ at_, ¬ (grantLaunchState merge 0).native.choice.candidate key at_ := fun _ h => h
  have one : ∀ at_, ¬ (grantLaunchState merge 1).native.choice.candidate key at_ :=
    captureNoChoice (grantLaunchState merge 0).native.choice (grantLaunchState merge 0).fleet
      (grantLaunchState merge 1).fleet zero (noChoiceWithoutAuthority rfl)
  have two : ∀ at_, ¬ (grantLaunchState merge 2).native.choice.candidate key at_ :=
    captureNoChoice (grantLaunchState merge 1).native.choice (grantLaunchState merge 1).fleet
      (grantLaunchState merge 2).fleet one (noChoiceWithoutAuthority rfl)
  have three : ∀ at_, ¬ (grantLaunchState merge 3).native.choice.candidate key at_ :=
    captureNoChoice (grantLaunchState merge 2).native.choice (grantLaunchState merge 2).fleet
      (grantLaunchState merge 3).fleet two (noChoiceWithoutAuthority rfl)
  have four : ∀ at_, ¬ (grantLaunchState merge 4).native.choice.candidate key at_ :=
    captureNoChoice (grantLaunchState merge 3).native.choice (grantLaunchState merge 3).fleet
      (grantLaunchState merge 4).fleet three (noChoiceWithoutAuthority rfl)
  exact four

private theorem liveChoice (merge : OpaqueMerge.State) : NativeChoice.ready (Cascade.architectReadyState merge).fleet key := by
  refine ⟨⟨⟨row, rfl, rfl, Or.inl rfl⟩, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩,
    ?_, ?_, ?_⟩, 3, rfl, rfl⟩
  · intro id ask noWait; cases noWait
  · intro id req noReq; cases noReq
  · intro duty openDuty
    cases duty with
    | work id => obtain ⟨d, found, _⟩ := openDuty; cases found
    | refusal id => obtain ⟨d, found, _⟩ := openDuty; cases found
    | parent id => obtain ⟨_, _, ⟨d, found⟩, _, _⟩ := openDuty; cases found

private def opened (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := Cascade.architectReadyState merge
  { s with
    fleet := NativeChoice.openOwed s.fleet key 9 0 1
    native := { s.native with choice := s.native.choice.openChoice key 9 } }

private theorem openStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (Cascade.architectReadyState merge) .dispatch (.openChoice key 9) (opened merge) := by
  let s := Cascade.architectReadyState merge
  have candidate : s.native.choice.candidate key 0 :=
    Or.inr ⟨liveChoice merge, noChoiceWithoutAuthority (f := (grantLaunchState merge 6).fleet) rfl,
      noChoiceBeforeReady merge, rfl⟩
  exact .openChoice _ key 9 0 {} rfl candidate (liveChoice merge).1 ⟨rfl, rfl⟩ rfl

def architectChoiceState (merge : OpaqueMerge.State) : RuleRunner.State := opened merge

theorem architectChoiceFromBoot (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (grantLaunchState merge 0) (architectChoiceState merge) :=
  .next (Cascade.architectReadyFromBoot merge) (openStep merge)

#print axioms architectChoiceFromBoot

def architectChoicePrefix (merge : OpaqueMerge.State) : Prefix Original 9 :=
  Contracts.Proofs.R12b2.appendNative (Cascade.architectReadyPrefix merge) .dispatch (.openChoice key 9)
    (architectChoiceState merge) (openStep merge) (Or.inr (Or.inl trivial))

#print axioms architectChoicePrefix

private def captured (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private def ticked (s : RuleRunner.State) : RuleRunner.State :=
  captured s .tick { s.fleet with now := s.fleet.now + 1 }

private def atDeadline (merge : OpaqueMerge.State) : RuleRunner.State := ticked (opened merge)

private def nudged (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := atDeadline merge
  captured s nudgeLabel (NativeTiming.mapDaemon s.fleet fun d => { d with nudged := put d.nudged 9 (some 1) })

private def delivered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := nudged merge
  let next := { s.native.duties with reads := put s.native.duties.reads (.work 9, 3) (some key) }
  { s with native := s.native.captureDutyInput next s.native.finalization (.work 9) 3 1 }

private def replacementCut (merge : OpaqueMerge.State) : RuleRunner.State := ticked (delivered merge)

private theorem tickStep {s : RuleRunner.State} (configured : s.native.limits = some {})
    (quiet : s.native.pendingInput = none) (gap : s.gap = none) (unattached : s.modeIssue = none) :
    RuleRunner.Step Original s .daemon (.fleet .tick) (ticked s) := by
  have mode : Original.permitsNativeFleet s .tick (ticked s).fleet := by
    simp [RuleRunner.Rules.permitsNativeFleet, configured, RuleRunner.Rules.allowsNormal, quiet]
  have drain : Original.permitsDrainFleet s .tick (ticked s).fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [configured]
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet s (.native (.tick _)) (by intro i h; rw [unattached] at h; cases h) gap trivial (Or.inl rfl) mode drain

private theorem nudgeStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (atDeadline merge) .daemon (.fleet nudgeLabel) (nudged merge) := by
  let s := atDeadline merge
  have actual : TimedFleet.Step s.fleet .daemon nudgeLabel (nudged merge).fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.nudgeArchitect _ 9 1 owed 3 rfl rfl (Nat.le_refl 1) rfl rfl) rfl) trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s nudgeLabel (nudged merge).fleet := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  have native : Original.permitsNativeFleet s nudgeLabel (nudged merge).fleet :=
    ⟨trivial, ⟨owed, 3, rfl, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩, ⟨rfl, rfl⟩,
      ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩, rfl, (by rintro ⟨_, _, _, missing, _⟩; cases missing), trivial⟩
  exact .fleet _ (.native actual) (by intro i h; cases h) rfl trivial (Or.inl rfl) native drain

private theorem deliverStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (nudged merge) .daemon (.dutyInput (.work 9) 3) (delivered merge) :=
  .dutyInput _ (.deliver (.delivery _ _ _ _ _ key ⟨owed, rfl, rfl, rfl⟩ ⟨row, rfl, rfl, Or.inl rfl⟩
    ⟨rfl, rfl⟩ ⟨rfl, trivial⟩)) (by intro i h; cases h)
    ((nudged merge).intakeOfReader (.work 9) 3 key
      (Or.inl ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, Or.inl rfl⟩))

/-- A real architect gets an idle choice, a real nudge and an exact duty
receipt. Replacement becomes lawful; only the chosen fault removes it. -/
theorem bootedSilentReplacement (merge : OpaqueMerge.State) :
    ∃ before atLimit after : RuleRunner.State, ∃ probe : ClockProbe,
      RuleRunner.Path Original (grantLaunchState merge 0) before ∧
      (world before).dispatch.obligations probe.obligation = some probe.duty ∧
      (world before).currentArchitect probe.duty.key probe.attempt ∧
      probe.duty.deadline ≤ (timed before).now ∧
      RuleRunner.Step Original before .daemon (.fleet nudgeLabel) (nudged merge) ∧
      RuleRunner.Step Original (nudged merge) .daemon (.dutyInput (.work 9) 3) (delivered merge) ∧
      RuleRunner.Step Original (delivered merge) .daemon (.fleet .tick) atLimit ∧
      RuleRunner.Step Original atLimit .daemon (.replaceSilent probe.obligation probe.attempt) after ∧
      (world after).daemon.attempts probe.attempt = some ⟨probe.duty.key, .architect, .ended⟩ ∧
      (∀ p next, ¬ RuleRunner.Step silentRules atLimit p (.replaceSilent probe.obligation probe.attempt) next) := by
  have noWait : ¬ (world (replacementCut merge)).openPersonWait key := by
    rintro ⟨id, ask, registered, _⟩
    cases registered
  have replacement : RuleRunner.Step Original (replacementCut merge) .daemon (.replaceSilent 9 3) _ :=
    .replaceSilent _ 9 3 owed {} 1 rfl rfl rfl ⟨row, rfl, rfl, Or.inl rfl⟩ ⟨rfl, rfl⟩ rfl noWait
      (Or.inl ⟨1, rfl, rfl, Nat.le_refl 2⟩) rfl
      (Or.inl ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩)
  refine ⟨atDeadline merge, replacementCut merge, _, ⟨9, owed, 3⟩, ?_, rfl, ⟨rfl, rfl⟩, Nat.le_refl 1,
    nudgeStep merge, deliverStep merge, tickStep rfl rfl rfl rfl, replacement, rfl, ?_⟩
  · exact .next (.next (Cascade.architectReadyFromBoot merge) (openStep merge)) (tickStep rfl rfl rfl rfl)
  · intro p next step
    cases step
    exact (by assumption : False)

#print axioms bootedSilentReplacement

private def nudgedPrefix (merge : OpaqueMerge.State) : Prefix Original 11 :=
  let p := Contracts.Proofs.R12b2.appendNative (architectChoicePrefix merge) .daemon (.fleet .tick)
    (atDeadline merge) (tickStep rfl rfl rfl rfl) (Or.inr (Or.inl trivial))
  Contracts.Proofs.R12b2.appendNative p .daemon (.fleet nudgeLabel) (nudged merge) (nudgeStep merge)
    (Or.inr (Or.inl trivial))

def deliveredPrefix (merge : OpaqueMerge.State) : Prefix Original 12 :=
  Contracts.Proofs.R12b2.appendNative (nudgedPrefix merge) .daemon (.dutyInput (.work 9) 3)
    (delivered merge) (deliverStep merge) (Or.inr (Or.inl trivial))

def replacementPrefix (merge : OpaqueMerge.State) : Prefix Original 13 :=
  Contracts.Proofs.R12b2.appendNative (deliveredPrefix merge) .daemon (.fleet .tick) (replacementCut merge)
    (tickStep rfl rfl rfl rfl) (Or.inr (Or.inl trivial))

def silentMutantPrefix (merge : OpaqueMerge.State) : Prefix silentRules 13 :=
  replaySharedWorkPrefix .silence (replacementPrefix merge)
    (by
      intro n early
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega)
    (by
      intro n early
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first
      | exact .fleet _
      | exact .eligibility _
      | exact .ingress _
      | exact .ready _
      | exact .choice _ _
      | exact .dutyInput _ _
      | omega)

private def replaced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := replacementCut merge
  { s with fleet := { s.fleet with
      fleet := s.fleet.afterFailure 3 ⟨key, .architect, s.fleet.now⟩ .endedWithoutAct } }

private theorem replace (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (replacementCut merge) .daemon (.replaceSilent 9 3) (replaced merge) := by
  have noWait : ¬ (world (replacementCut merge)).openPersonWait key := by
    rintro ⟨id, ask, registered, _⟩
    cases registered
  exact .replaceSilent _ 9 3 owed {} 1 rfl rfl rfl ⟨row, rfl, rfl, Or.inl rfl⟩ ⟨rfl, rfl⟩ rfl noWait
    (Or.inl ⟨1, rfl, rfl, Nat.le_refl 2⟩) rfl
    (Or.inl ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩)

def silentOriginalPrefix (merge : OpaqueMerge.State) : Prefix Original 14 :=
  Contracts.Proofs.R12b2.appendNative (replacementPrefix merge) .daemon (.replaceSilent 9 3)
    (replaced merge) (replace merge) (Or.inr (Or.inl trivial))

private def silentMutantTickPrefix (merge : OpaqueMerge.State) : Prefix silentRules 14 :=
  let p := silentMutantPrefix merge
  Contracts.Proofs.R12b2.appendNative p .daemon (.fleet .tick) (ticked (p.state 13))
    (sharedWorkStep .silence (.fleet _) (tickStep rfl rfl rfl rfl)) (Or.inr (Or.inl trivial))

def silenceVariant : Bool → Audit.Variant
  | false => .original
  | true => .dropsSilentReplacement

private def silenceSelected (fault : Bool) (merge : OpaqueMerge.State) : Prefix { fleet := silenceVariant fault } 14 :=
  match fault with
  | false => silentOriginalPrefix merge
  | true => silentMutantTickPrefix merge

def silenceReceiptedPrefix (fault : Bool) (merge : OpaqueMerge.State) :
    Prefix { fleet := silenceVariant fault } 17 :=
  WorkStop.appendReceipt (silenceVariant fault) (silenceSelected fault merge) (.grant 3) (.grant (.committed ⟨0, 2⟩))
    (by intro id h; cases h) (by cases fault <;> intro h <;> cases h) (by cases fault <;> rfl)
    (by cases fault <;> rfl) (by cases fault <;> rfl) (by cases fault <;> rfl) (by cases fault <;> rfl)

#print axioms silenceReceiptedPrefix

#print axioms silentMutantPrefix
#print axioms silentOriginalPrefix

end Engine.V7.Proofs.R12b2.ArchitectSilence
