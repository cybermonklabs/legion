import Engine.Proofs.R12a.CounterexampleEffects

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6
open TimedFleet

private def actor : ReleaseActor := .operator 7
private def noEnds : Table Nat Unit := fun _ => none
private def endOne := put noEnds 1 (some ())
private def endBoth := put endOne 2 (some ())

private def snapshot (release : Fleet.Release) (who : Option ReleaseActor)
    (ends : Table Nat Unit) (now : Nat) : RuleRunner.State :=
  { fleet := { fleet := { engine := { world := {} }, release }, releaseActor := who, now }
    merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
    mode := OpaqueModeDrain.initial .a2
    native := { limits := some {}, releaseEnds := ends } }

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

private theorem snapshotMove {rules : Rules} {release nextRelease who nextWho ends now nextNow e}
    (quiet : Quiet e)
    (move : TimedFleet.Audit.MoveWith rules.fleet (snapshot release who ends now).fleet .daemon e
      (snapshot nextRelease nextWho ends nextNow).fleet)
    (allowed : rules.permitsNativeFleet (snapshot release who ends now) e (snapshot nextRelease nextWho ends nextNow).fleet) :
    RuleRunner.Step rules (snapshot release who ends now) .daemon (.fleet e)
      (snapshot nextRelease nextWho ends nextNow) := by
  let s := snapshot release who ends now
  let t := snapshot nextRelease nextWho ends nextNow
  have permits : rules.permitsDrainFleet s e t.fleet :=
    NativeDrain.State.permitsUntracked (fun _ => rfl) (fun _ _ => rfl) (quietQueue quiet _)
      (fun _ _ impossible => by cases impossible)
  let output : RuleRunner.State := { s with fleet := t.fleet, native := s.native.captureFleet s.fleet e t.fleet }
  have actual : RuleRunner.Step rules s .daemon (.fleet e) output :=
    .fleet _ move (by simp [RuleRunner.State.keepsMode, s, snapshot]) rfl
      (by cases quiet <;> trivial)
      (Or.inr (by cases quiet <;> simp [TimedFleet.ParentCapacityControls.removedRule])) allowed permits
  have same : s.native.captureFleet s.fleet e t.fleet = t.native := by
    have frame := quietDrain (before := s.fleet) (after := t.fleet) quiet s.native.drain
    have configured : s.native.limits.isSome = true := rfl
    simp only [RuleRunner.NativeState.captureFleet, configured, ite_true, frame]
    cases quiet <;> rfl
  have outputExact : output = t := by
    change { s with fleet := t.fleet, native := s.native.captureFleet s.fleet e t.fleet } = t
    rw [same] <;> rfl
  exact outputExact ▸ actual

private def selectedRules (bad : Bool) : Rules :=
  { fleet := if bad then .staleReleaseCompletion else .original }

private def staleState (bad : Bool) : Nat → RuleRunner.State
  | 0 => snapshot (.ready 0) none noEnds 0
  | 1 => snapshot (.active 1) (some actor) noEnds 0
  | 2 => snapshot (.active 1) (some actor) endOne 0
  | 3 => snapshot (.ready 1) none endOne 0
  | 4 => snapshot (.active 2) (some actor) endOne 0
  | 5 | 6 => snapshot (.active 2) (some actor) endBoth 0
  | 7 => if bad then snapshot (.ready 1) none endBoth 0 else snapshot (.active 2) (some actor) endBoth 1
  | n + 8 => snapshot (.ready (if bad then 1 else 2)) none endBoth (n + 1)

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
        rintro (⟨id, ticket, missing, _⟩ | ⟨key, ⟨x, res, absent, _⟩, _⟩ |
          ⟨key, _, _, ⟨x, missing, _⟩, _⟩)
        · cases missing.1
        · exact List.not_mem_nil absent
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
    exact ⟨staleStep bad n, rfl, Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, empty]))⟩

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

local macro "stale_cases" n:ident bad:ident : tactic =>
  `(tactic| rcases $n with _ | (_ | (_ | (_ | (_ | (_ | (_ | (_ | _))))))) <;> cases $bad <;>
    simp_all [staleRun, staleEvent, staleScript, Seen, timedEvent, RuleRunner.Event.capturedFleet,
      nativeInputAt, Input.isNativeIntake])

private theorem staleFits (bad : Bool) : FitsInputs (staleRun bad) staleScriptTrace := by
  refine ⟨⟨?forward, ?backward⟩, ?ready, ?stop, ?connected, ?answer, ?beginInput, ?endInput,
    ?loss, ?disconnect, ?agent, ?arrive, ?lost, ?silence, ?controller, ?dispatch,
    ?delivered, ?listed, ?ordered, rfl⟩
  case forward =>
    intro n
    stale_cases n bad
  case backward =>
    intro n entry typed arrived
    stale_cases n bad
  case ready =>
    intro n id
    stale_cases n bad
  case stop =>
    intro n receipt
    stale_cases n bad
  case connected =>
    intro n id connected
    stale_cases n bad
  case answer =>
    intro n ask answered
    stale_cases n bad
  case beginInput =>
    intro n episode begun
    stale_cases n bad
  case endInput =>
    intro n episode
    stale_cases n bad
  case loss =>
    intro n id lost
    stale_cases n bad
  case disconnect =>
    intro n disconnected
    stale_cases n bad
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

private theorem staleCausal (bad : Bool) : CausalInputs (staleRun bad) staleScriptTrace := by
  refine ⟨staleFits bad, ?_, ?_, ?_⟩
  · intro n id arrived
    stale_cases n bad
  · intro n stop arrived
    stale_cases n bad
  · intro n req arrived
    stale_cases n bad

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

theorem staleCompletionCausalCounterexample :
    ∃ (good : Runner Original) (bad : Runner { fleet := .staleReleaseCompletion }) input,
      Boots good ∧ Boots bad ∧ CausalInputs good input ∧ CausalInputs bad input ∧
      ClockRuns good ∧ ClockRuns bad ∧ ReleaseOperatorService good ∧ ReleaseOperatorService bad ∧
      (∀ n ≤ 6, good.state n = bad.state n ∧ good.sender n = bad.sender n) ∧
      (∀ n < 6, good.owner n = bad.owner n ∧ good.event n = bad.event n ∧ good.senderEvent n = bad.senderEvent n) ∧
      input.at 5 = some (.releaseEnd 1) ∧ ¬ Seen good 6 (.finishRelease 1) ∧
      Seen bad 6 (.finishRelease 1) ∧ (fleet (good.state 7)).release = .active 2 ∧
      (fleet (bad.state 7)).startsOpen ∧ ¬ ReleaseProgress bad (project bad input) ∧
      ¬ robustness bad (project bad input) := by
  have wrong := staleEpisodeBreaksReleaseSafety (r := staleRun true) (n := 6) rfl (by decide : 1 < 2) rfl
  refine ⟨staleRun false, staleRun true, staleScriptTrace, staleBoot false, staleBoot true, staleCausal false,
    staleCausal true, staleClockRuns false, staleClockRuns true, staleOperator false, staleOperator true,
    ?_, ?_, rfl, by decide, rfl, rfl, ⟨1, rfl⟩, fun good => wrong good.2.1, fun good => wrong good.2.2.2.1⟩
  · intro n before
    rcases n with _ | (_ | (_ | (_ | (_ | (_ | (_ | n)))))) <;> first | exact ⟨rfl, rfl⟩ | omega
  · intro n before
    rcases n with _ | (_ | (_ | (_ | (_ | (_ | n))))) <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

#print axioms staleCompletionCausalCounterexample

/-- Begin and finish episode 1, begin episode 2, then replay the old end.
Both runners saw the exact same raw replay. Only the selected mutant reopens. -/
theorem staleCompletionBreaksReleaseSafety :
    ∃ (good : Runner Original) (bad : Runner { fleet := .staleReleaseCompletion }),
      Boots good ∧ Boots bad ∧ (∀ n ≤ 6, good.state n = bad.state n) ∧
      good.event 5 = .releaseEndInput 1 ∧ bad.event 5 = .releaseEndInput 1 ∧
      (fleet (good.state 7)).release = .active 2 ∧ (fleet (bad.state 7)).release = .ready 1 ∧
      ¬ ReleaseSafe bad := by
  refine ⟨staleRun false, staleRun true, staleBoot false, staleBoot true, ?_, rfl, rfl, rfl, rfl, ?_⟩
  · intro n bound
    rcases n with _ | (_ | (_ | (_ | (_ | (_ | (_ | n)))))) <;> first | rfl | omega
  · exact staleEpisodeBreaksReleaseSafety (r := staleRun true) (n := 6) rfl (by decide : 1 < 2) rfl

#print axioms staleCompletionBreaksReleaseSafety

end Engine.V7.Contracts.Proofs.R12a
