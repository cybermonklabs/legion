import Engine.Proofs.R12a2.QuietTail
import Engine.Proofs.R12a2.CloseMail

namespace Engine.V7.Contracts.Proofs.R12a2

open Engine.V6
open TimedFleet

private theorem staleEpisodeBreaksReleaseSafety {rules : Rules} {r : Runner rules} {n current stale}
    (releasing : (fleet (r.state n)).release = .active current) (older : stale < current)
    (finished : Seen r n (.finishRelease stale)) : ¬ ReleaseSafe r := by
  intro safe
  have episode := Fleet.Release.active.inj (releasing.symm.trans (safe.1 n stale finished).1)
  omega

private theorem singleFault : SingleFault { fleet := .staleReleaseCompletion } := by
  unfold SingleFault
  left
  refine ⟨by decide, ?_⟩
  intro property member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with h | h | h | h | h | h | h | h | h | h | h | h | h | h | h <;>
    subst property <;> exact fun mismatch => mismatch rfl

private def actor : ReleaseActor := .operator 7
private def noEnds : Table Nat Unit := fun _ => none
private def endOne := put noEnds 1 (some ())
private def endBoth := put endOne 2 (some ())

private def snapshot (release : Fleet.Release) (who : Option ReleaseActor)
    (ends : Table Nat Unit) (now : Nat) (debt : RuleRunner.ReleaseDebt := {}) : RuleRunner.State :=
  { fleet := { fleet := { engine := { world := {} }, release }, releaseActor := who, now }
    merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
    mode := OpaqueModeDrain.initial .a2
    native := { limits := some {}, releaseEnds := ends, releaseDebt := debt } }

private def releaseDebt (before : TimedFleet.State) (episode : Nat) : RuleRunner.ReleaseDebt where
  architect := fun gap key => gap = episode ∧ before.fleet.release = .active episode ∧
    before.fleet.admission.wanted key ∧ ¬ LiveOrReplacing before.fleet.engine.world key ∧
    RuleRunner.nativeDeciderOwns {} before key
  worker := fun gap key id => gap = episode ∧ before.fleet.release = .active episode ∧
    before.current key ∧ before.fleet.hasAdmittedSlot key ∧
    before.fleet.engine.world.daemon.attempts id = none ∧
    RuleRunner.nativeDeciderOwns {} before key ∧ RuleRunner.currentWorkerAuthorization {} before key id

private def episodeDebt (active completed : Nat) : RuleRunner.ReleaseDebt :=
  releaseDebt (snapshot (.active active) (some actor) noEnds 0).fleet completed

private def nextDebt (s : RuleRunner.State) (event : TimedFleet.Event) : RuleRunner.ReleaseDebt :=
  match event with
  | .finishRelease episode => { releaseDebt s.fleet episode with issued := s.native.releaseDebt.issued }
  | _ => s.native.releaseDebt

private inductive Quiet : TimedFleet.Event → Prop where
  | tick : Quiet .tick
  | begin (episode : Nat) : Quiet (.beginRelease episode)
  | finish (episode : Nat) : Quiet (.finishRelease episode)

private theorem quietQueue {before after : TimedFleet.State} {event} (quiet : Quiet event)
    (drain : NativeDrain.State) (i : IssueId) (address : NativeDrain.Addr) :
    NativeDrain.captureQueue drain before after event i address = none := by
  obtain ⟨kind, id⟩ := address
  cases quiet <;> cases kind <;> rfl

private theorem quietReceipt {before after : TimedFleet.State} {event} (quiet : Quiet event)
    (i : IssueId) (address : NativeDrain.Addr) : NativeDrain.captureCommit before after event i address = false := by
  obtain ⟨kind, id⟩ := address
  cases quiet <;> cases kind <;> rfl

private theorem quietDrain {before after : TimedFleet.State} {event} (quiet : Quiet event)
    (d : NativeDrain.State) : d.afterFleet before event after = d := by
  have rows : (d.afterFleet before event after).rows = d.rows := by
    funext i
    exact NativeDrain.afterFleet_other (fun a => ⟨quietQueue quiet d i a, quietReceipt quiet i a⟩)
  change { d with rows := (d.afterFleet before event after).rows } = d
  rw [rows]

private theorem snapshotMove {rules : Rules} {release nextRelease who nextWho ends now nextNow e debt}
    (quiet : Quiet e)
    (move : TimedFleet.Audit.MoveWith rules.fleet (snapshot release who ends now debt).fleet .daemon e
      (snapshot nextRelease nextWho ends nextNow).fleet)
    (allowed : rules.permitsNativeFleet (snapshot release who ends now debt) e (snapshot nextRelease nextWho ends nextNow).fleet) :
    RuleRunner.Step rules (snapshot release who ends now debt) .daemon (.fleet e)
      (snapshot nextRelease nextWho ends nextNow (nextDebt (snapshot release who ends now debt) e)) := by
  let s := snapshot release who ends now debt
  let t := snapshot nextRelease nextWho ends nextNow (nextDebt s e)
  have permits : rules.permitsDrainFleet s e t.fleet :=
    NativeDrain.State.permitsUntracked (fun _ => rfl) (fun _ _ => rfl) (quietQueue quiet _)
      (fun _ _ impossible => by cases impossible)
  let output : RuleRunner.State := { s with fleet := t.fleet, native := s.native.captureFleet s.fleet e t.fleet }
  have actual : RuleRunner.Step rules s .daemon (.fleet e) output :=
    .fleet _ move (by intro _ impossible; cases impossible) rfl
      (by cases quiet <;> trivial)
      (Or.inr (by cases quiet <;> cases rules.parent <;>
        simp [TimedFleet.ParentCapacityControls.Variant.keeps, TimedFleet.ParentCapacityControls.removedRule])) allowed permits
  have same : s.native.captureFleet s.fleet e t.fleet = t.native := by
    have frame := quietDrain (before := s.fleet) (after := t.fleet) quiet s.native.drain
    have configured : s.native.limits.isSome = true := rfl
    simp only [RuleRunner.NativeState.captureFleet, configured, ite_true, frame]
    cases quiet <;> rfl
  have outputExact : output = t := by
    change { s with fleet := t.fleet, native := s.native.captureFleet s.fleet e t.fleet } = t
    rw [same] <;> rfl
  rw [outputExact] at actual
  exact actual

private def selectedRules (bad : Bool) : Rules :=
  { fleet := if bad then .staleReleaseCompletion else .original }

private def staleState (bad : Bool) : Nat → RuleRunner.State
  | 0 => snapshot (.ready 0) none noEnds 0
  | 1 => snapshot (.active 1) (some actor) noEnds 0
  | 2 => snapshot (.active 1) (some actor) endOne 0
  | 3 => snapshot (.ready 1) none endOne 0 (episodeDebt 1 1)
  | 4 => snapshot (.active 2) (some actor) endOne 0 (episodeDebt 1 1)
  | 5 | 6 => snapshot (.active 2) (some actor) endBoth 0 (episodeDebt 1 1)
  | 7 => if bad then snapshot (.ready 1) none endBoth 0 (episodeDebt 2 1)
        else snapshot (.active 2) (some actor) endBoth 1 (episodeDebt 1 1)
  | n + 8 => snapshot (.ready (if bad then 1 else 2)) none endBoth (n + 1)
      (episodeDebt 2 (if bad then 1 else 2))

private def staleEvent (bad : Bool) : Nat → RuleRunner.Event
  | 0 => .fleet (.beginRelease 1)
  | 1 => .releaseEndInput 1
  | 2 => .fleet (.finishRelease 1)
  | 3 => .fleet (.beginRelease 2)
  | 4 => .releaseEndInput 2
  | 5 => .releaseEndInput 1
  | 6 => .fleet (if bad then .finishRelease 1 else .tick)
  | 7 => .fleet (if bad then .tick else .finishRelease 2)
  | _ => .fleet .tick

private theorem staleStep (bad : Bool) (n : Nat) :
    RuleRunner.Step (selectedRules bad) (staleState bad n) .daemon (staleEvent bad n) (staleState bad (n + 1)) := by
  rcases n with _ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | n)))))))
  · exact snapshotMove (.begin 1)
      (.native (.beginRelease _ 1 actor _ (Or.inr (Or.inl rfl)) (.releaseBegan _ 0 1 rfl (by decide))))
      ⟨trivial, .inl ⟨rfl, .inl (by cases bad <;> decide)⟩⟩
  · exact .releaseEndInput _ 1
  · exact snapshotMove (.finish 1) (.native (.finishRelease _ 1 actor _ rfl (.releaseFinished _ 1 rfl))) ⟨trivial, rfl⟩
  · exact snapshotMove (.begin 2)
      (.native (.beginRelease _ 2 actor _ (Or.inr (Or.inr (by
        rintro (⟨id, ticket, missing, _⟩ | ⟨key, ⟨row, missing, _⟩, _⟩ |
          ⟨key, req, work, ⟨row, missing, _⟩, _⟩)
        · cases missing.1
        · cases missing
        · cases missing)))
        (.releaseBegan _ 1 2 rfl (by decide))))
      ⟨trivial, .inl ⟨rfl, .inl (by cases bad <;> decide)⟩⟩
  · exact .releaseEndInput _ 2
  · exact .releaseEndInput _ 1
  · cases bad
    · exact snapshotMove .tick (.native (.tick _)) ⟨trivial, trivial⟩
    · exact snapshotMove (.finish 1) (.staleReleaseCompletion _ 1 2 actor rfl rfl rfl (by decide)) ⟨trivial, rfl⟩
  · cases bad
    · exact snapshotMove (.finish 2) (.native (.finishRelease _ 2 actor _ rfl (.releaseFinished _ 2 rfl))) ⟨trivial, rfl⟩
    · exact snapshotMove .tick (.native (.tick _)) ⟨trivial, trivial⟩
  · exact snapshotMove .tick (.native (.tick _)) ⟨trivial, trivial⟩

private def staleRun (bad : Bool) : Runner (selectedRules bad) where
  state := staleState bad
  owner _ := .daemon
  event := staleEvent bad
  sender _ := {}
  senderEvent _ := none
  valid n := by
    have empty : (staleState bad n).native.pendingInput = none := by
      rcases n with _ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | n))))))) <;> cases bad <;> rfl
    simp only [Nat.not_lt_zero, ite_false]
    exact CloseMail.normalLocalStep (staleStep bad n) (by simp [RuleRunner.Rules.allowsNormal, empty])

private theorem staleBoot (bad : Bool) : Boots (staleRun bad) := by
  refine ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro cursor missing
    cases missing
  · intro cursor missing
    cases missing

private def staleScript : Nat → Option Input
  | 0 => some (.releaseBegin 1)
  | 1 => some (.releaseEnd 1)
  | 3 => some (.releaseBegin 2)
  | 4 => some (.releaseEnd 2)
  | 5 => some (.releaseEnd 1)
  | _ => none

private def staleScriptTrace : InputTrace :=
  { script := staleScript
    arrival := fun n => if (staleScript n).isSome then some n else none
    limits := {} }

@[simp] private theorem staleAt (n : Nat) : staleScriptTrace.at n = staleScript n := by
  unfold InputTrace.at staleScriptTrace
  cases entry : staleScript n <;> simp [entry]

private theorem arrivalIdentity (n index : Nat) (found : staleScriptTrace.arrival n = some index) :
    n = index := by
  change (if (staleScript n).isSome then some n else none) = some index at found
  split at found
  · exact Option.some.inj found
  · cases found

private theorem staleFits (bad : Bool) : FitsInputs (staleRun bad) staleScriptTrace := by
  refine ⟨⟨?forward, ?backward⟩, ?ready, ?stop, ?connected, ?answer, ?beginInput, ?endInput,
    ?loss, ?disconnect, ?agent, ?arrive, ?lost, ?silence, ?controller, ?dispatch,
    ?delivered, ?listed, ?ordered, rfl⟩
  case agent =>
    intro n event tag agent
    cases agent
  case arrive =>
    intro n request tag
    cases tag
  case lost =>
    intro n request tag
    cases tag
  case silence =>
    intro n request tag
    cases tag
  case controller =>
    intro n event controller
    cases controller
  case dispatch =>
    intro n event dispatch
    cases dispatch
  case delivered =>
    intro index entry scripted _
    change staleScript index = some entry at scripted
    exact ⟨index, by simp [staleScriptTrace, scripted]⟩
  case listed =>
    intro n index arrived
    have same := arrivalIdentity n index arrived
    subst index
    change (if (staleScript n).isSome then some n else none) = some n at arrived
    cases known : staleScript n with
    | none => simp [known] at arrived
    | some entry => simp [staleScriptTrace, known]
  case ordered =>
    intro n m i j before atN atM
    rw [← arrivalIdentity n i atN, ← arrivalIdentity m j atM]
    exact before
  all_goals
    intro n
    rcases n with _ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | _))))))) <;> cases bad <;>
      simp [staleRun, staleEvent, staleScript, Seen, timedEvent, RuleRunner.Event.capturedFleet,
        nativeInputAt, Input.isNativeIntake]
  all_goals
    rintro entry typed rfl
    exact typed

private theorem staleCausal (bad : Bool) : CausalInputs (staleRun bad) staleScriptTrace := by
  refine ⟨staleFits bad, ?_, ?_, ?_⟩
  all_goals
    intro n
    rcases n with _ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | _))))))) <;> cases bad <;>
      simp [staleRun, staleEvent, staleScript]

private theorem staleClockRuns (bad : Bool) : ClockRuns (staleRun bad) := by
  intro n deadline
  refine ⟨max n deadline + 8, by omega, ?_⟩
  change deadline ≤ max n deadline + 1
  omega

private theorem staleOperator (bad : Bool) : ReleaseOperatorService (staleRun bad) := by
  intro n episode active absent
  rcases n with _ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | _))))))) <;> cases bad <;>
    simp [staleRun, staleState, snapshot] at active
  all_goals subst episode
  all_goals first
  | exact ⟨1, Nat.le_refl _, rfl, rfl⟩
  | exact ⟨4, Nat.le_refl _, rfl, rfl⟩
  | cases absent

private theorem staleFrames (bad : Bool) (n : Nat) (after : 8 ≤ n) :
    ∃ frame : QuietTail.Frame, (staleRun bad).state n = frame.state ∧ (staleRun bad).sender n = {} := by
  rw [← Nat.sub_add_cancel after]
  exact ⟨{ merge := (snapshot (.ready 0) none noEnds 0).merge, limits := {},
           now := n - 8 + 1, release := if bad then 1 else 2, releaseEnds := endBoth,
           releaseDebt := episodeDebt 2 (if bad then 1 else 2), noParent := fun _ => rfl },
    rfl, rfl⟩

private theorem staleTemporal (bad : Bool) : Temporal (staleRun bad) := by
  cases bad
  · exact QuietTail.temporal (variant := .original) (r := staleRun false) (cut := 8)
      (staleFrames false) (staleClockRuns false) (staleOperator false)
  · exact QuietTail.temporal (variant := .staleRelease) (r := staleRun true) (cut := 8)
      (staleFrames true) (staleClockRuns true) (staleOperator true)

theorem staleReleaseControlFromSafety (property : ∀ {rules}, Scenario rules)
    (original : CertifiedOriginal Temporal property)
    (checksRelease : ∀ {rules} (r : Runner rules) (b : Boundary), property r b → ReleaseSafe r) :
    StaleReleaseControl property := by
  unfold StaleReleaseControl ExactControl
  refine ⟨singleFault, original,
    staleRun false, staleRun true, staleScriptTrace, staleScriptTrace, 6, (2, 1),
    staleBoot false, staleBoot true, staleCausal false, staleCausal true, rfl, ?_, ?_, ?_, ?_,
    staleTemporal false, staleTemporal true, ⟨rfl, by decide⟩, ⟨rfl, by decide⟩,
    ⟨(by intro seen; cases seen), rfl⟩, ⟨rfl, ⟨1, rfl⟩⟩, ?_, ?_⟩
  · exact ⟨rfl, rfl, fun _ _ => rfl, fun impossible => by cases impossible⟩
  · refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> intros <;> rfl
  · intro n before
    rcases n with _ | (_ | (_ | (_ | (_ | (_ | (_ | n)))))) <;> first | exact ⟨rfl, rfl⟩ | omega
  · intro n before
    rcases n with _ | (_ | (_ | (_ | (_ | (_ | n))))) <;> first | exact ⟨rfl, rfl, rfl⟩ | omega
  · exact original (staleRun false) staleScriptTrace (staleBoot false) (staleCausal false) (staleTemporal false)
  · intro accepted
    exact staleEpisodeBreaksReleaseSafety (r := staleRun true) (n := 6) rfl
      (by decide : 1 < 2) rfl (checksRelease _ _ accepted)

theorem staleCompletionControlOfReleaseProgress (original : CertifiedOriginal Temporal ReleaseProgress) :
    r12_13_staleCompletion :=
  staleReleaseControlFromSafety ReleaseProgress original (fun _ _ good => good.2.1)

#print axioms staleReleaseControlFromSafety
#print axioms staleCompletionControlOfReleaseProgress

def StaleCompletionCounterexample (rules : Rules) : Prop :=
    ∃ (good : Runner Original) (bad : Runner rules) (input : InputTrace),
      Boots good ∧ Boots bad ∧ CausalInputs good input ∧ CausalInputs bad input ∧
      Temporal good ∧ Temporal bad ∧
      (∀ n ≤ 6, good.state n = bad.state n ∧ good.sender n = bad.sender n) ∧
      (∀ n < 6, good.owner n = bad.owner n ∧ good.event n = bad.event n ∧ good.senderEvent n = bad.senderEvent n) ∧
      input.at 5 = some (.releaseEnd 1) ∧ ¬ Seen good 6 (.finishRelease 1) ∧
      Seen bad 6 (.finishRelease 1) ∧ (fleet (good.state 7)).release = .active 2 ∧
      (fleet (bad.state 7)).startsOpen ∧ ¬ ReleaseProgress bad (project bad input)

theorem staleCompletionCausalCounterexample :
    StaleCompletionCounterexample { fleet := .staleReleaseCompletion } := by
  have wrong := staleEpisodeBreaksReleaseSafety (r := staleRun true) (n := 6) rfl (by decide : 1 < 2) rfl
  refine ⟨staleRun false, staleRun true, staleScriptTrace, staleBoot false, staleBoot true, staleCausal false,
    staleCausal true, staleTemporal false, staleTemporal true,
    ?_, ?_, rfl, (by intro seen; cases seen), rfl, rfl, ⟨1, rfl⟩, fun good => wrong good.2.1⟩
  · intro n before
    rcases n with _ | (_ | (_ | (_ | (_ | (_ | (_ | n)))))) <;> first | exact ⟨rfl, rfl⟩ | omega
  · intro n before
    rcases n with _ | (_ | (_ | (_ | (_ | (_ | n))))) <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

/-- At the same configured fork the old completion can also reopen
before the actual end for the active episode has arrived. -/
theorem staleCompletionCanPrecedeCurrentEnd :
    ∃ s t : RuleRunner.State,
      RuleRunner.Path { fleet := .staleReleaseCompletion } (staleState true 0) s ∧
      (fleet s).release = .active 2 ∧ s.native.releaseEnds 2 = none ∧
      RuleRunner.Step { fleet := .staleReleaseCompletion } s .daemon (.fleet (.finishRelease 1)) t ∧
      (fleet t).release = .ready 1 := by
  let s := staleState true 4
  let t := snapshot (.ready 1) none endOne 0 (episodeDebt 2 1)
  refine ⟨s, t, ?_, rfl, rfl, ?_, rfl⟩
  · exact .next (.next (.next (.next .initial (staleStep true 0)) (staleStep true 1))
      (staleStep true 2)) (staleStep true 3)
  · exact snapshotMove (.finish 1)
      (.staleReleaseCompletion _ 1 2 actor rfl rfl rfl (by decide)) ⟨trivial, rfl⟩

/-- A raw end after reopening is not service for the past active episode:
the operator obligation can only be discharged while that episode is active. -/
theorem unreenteredStaleReleaseCannotBeFair {r : Runner { fleet := .staleReleaseCompletion }} {n : Nat}
    (active : (fleet (r.state n)).release = .active 2) (unended : (r.state n).native.releaseEnds 2 = none)
    (stale : r.event n = .fleet (.finishRelease 1))
    (left : ∀ m > n, (fleet (r.state m)).release ≠ .active 2) : ¬ Temporal r := by
  intro fair
  obtain ⟨m, later, stillActive, ended⟩ := fair.2.2.2.2 n 2 active unended
  by_cases same : m = n
  · subst m
    rw [stale] at ended
    cases ended
  · exact left m (by omega) stillActive

#print axioms staleCompletionCanPrecedeCurrentEnd
#print axioms unreenteredStaleReleaseCannotBeFair

#print axioms StaleCompletionCounterexample
#print axioms staleCompletionCausalCounterexample

end Engine.V7.Contracts.Proofs.R12a2
