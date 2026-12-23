import Engine.Proofs.R12a.Row05SelfPass
import Engine.Proofs.R12a.CounterexampleEffects

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 TimedFleet

abbrev lostRecordRules : Rules := { fleet := .dropsFinalizationRecord }

/-- The failure is a selected handler occurrence, not suppressed input or
starvation. The original handler and the dropped handler share readiness. -/
theorem exactFinalizationRecordOrStutter {s : RuleRunner.State} {key result owed}
    {next : NativeDuties.State} {t : TimedFleet.State} {train : NativeFinalization.State}
    (ready : NativeDuties.Step s.native.duties s.fleet s.native.finalization .dispatch
      (.finalized key result owed) next t train)
    (originalKeepsMode : s.keepsMode t) :
    let recorded : RuleRunner.State := { s with fleet := t, native := { s.native with
      duties := next, finalization := train, choice := s.native.captureChoice s.fleet t } }
    RuleRunner.Step Original s .dispatch (.duties (.finalized key result owed)) recorded ∧
    RuleRunner.Step lostRecordRules s .dispatch (.duties (.finalized key result owed)) s ∧
    NativeFinalization.RecordedAt s.native.finalization recorded.native.finalization key result ∧
    ¬ NativeFinalization.RecordedAt s.native.finalization s.native.finalization key result := by
  have receipt : NativeFinalization.RecordedAt s.native.finalization train key result := by
    cases ready
    cases ‹NativeFinalization.Step _ _ _ _ _ _›
    exact ⟨by assumption, by simp [put]⟩
  refine ⟨.duties _ (event := .finalized key result owed) trivial ready originalKeepsMode,
    .dropFinalization _ key result owed rfl ready, receipt, ?_⟩
  intro impossible
  have contradictory := impossible.2
  rw [receipt.1] at contradictory
  cases contradictory

/-- This frame condition is enough to refute the row even when the faulty
runner is fair and takes the exact effect label indefinitely. -/
theorem noFinalizationReceiptBreaksTrain {r : Runner lostRecordRules} {b : Boundary}
    {n issue pr rev : Nat}
    (available : TrainAvailable b) (approved : b.trainApproved n issue pr rev)
    (never : ∀ m ≥ n, (r.state (m + 1)).native.finalization.recorded ⟨issue, pr, rev⟩ = none)
    (projects : ∀ m result, b.finalizedRecorded m issue pr rev result →
      NativeFinalization.RecordedAt (r.state m).native.finalization (r.state (m + 1)).native.finalization
        ⟨issue, pr, rev⟩ result.native) : ¬ OpaqueTrain r b := by
  refine lostRecordBreaksOpaqueTrain available approved ?_
  intro m later result observed
  have actual := (projects m result observed).2
  rw [never m later] at actual
  cases actual

#print axioms exactFinalizationRecordOrStutter

private def pendingKey : NativeFinalization.DeliveryKey := ⟨0, 7, 11⟩
private def originIssue : Issue := { row := ⟨.todo, false, ⟨0, 0⟩⟩ }
private def approvedIssue : Issue := { originIssue with closeBasis := { originIssue.closeBasis with
  results := put originIssue.closeBasis.results ⟨13, 11⟩ (some .holds) } }
private def authored := ({} : NativeFinalization.State).addImplementer pendingKey 3 4
private def candidate := { authored with candidates := put authored.candidates pendingKey (some 13) }
private def passed := candidate.setPass pendingKey 3 5 (some ())
private def approved := { passed with approvals := put passed.approvals pendingKey (some 13) }
private def outcome := { approved with outcomes := put approved.outcomes pendingKey (some .rejected) }
private def authoredState (train : NativeFinalization.State) : RuleRunner.State :=
  { unmanagedCreated with native := { unmanagedCreated.native with finalization := train } }
private def approvedFleet : TimedFleet.State :=
  NativeFinalization.approveFleet unmanagedCreated.fleet pendingKey originIssue 13
private def approvedState (train : NativeFinalization.State) : RuleRunner.State :=
  { (authoredState train) with fleet := approvedFleet }
private def recorded := { outcome with recorded := put outcome.recorded pendingKey (some .rejected) }
private def finalFleet := NativeDuties.openOwed approvedFleet ⟨0, 0⟩ 1
private def dutyRow : NativeDuties.State := ({} : NativeDuties.State).markSource (.finalized pendingKey .rejected) ⟨0, 0⟩ 1
private def recordedState : RuleRunner.State :=
  let s := approvedState outcome
  { s with fleet := finalFleet
           native := { s.native with duties := dutyRow, finalization := recorded
                                     choice := s.native.captureChoice s.fleet finalFleet } }

private theorem implementer : authored.isImplementer pendingKey 3 4 := by
  change 4 ∈ [4]
  exact List.mem_cons_self ..

private theorem witnessedPass : passed.independentEvidence pendingKey := by
  refine ⟨⟨3, 4, implementer⟩, ?_⟩
  intro task required
  have only : task = 3 := by
    by_cases same : task = 3
    · exact same
    · obtain ⟨who, member⟩ := required
      simp [NativeFinalization.State.isImplementer, passed, candidate, authored,
        NativeFinalization.State.setPass, NativeFinalization.State.addImplementer, put,
        NativeFinalization.TaskKey.mk.injEq, same] at member
  subst task
  refine ⟨5, rfl, ?_⟩
  change 5 ∉ [4]
  simp

private def recordProfile (bad : Bool) : Rules := if bad then lostRecordRules else Original

private theorem trainTapeSteps (bad : Bool) :
    RuleRunner.Step (recordProfile bad) unmanagedCreated .dispatch
      (.trainInput (.implementation pendingKey 3 4)) (authoredState authored) ∧
    RuleRunner.Step (recordProfile bad) (authoredState authored) .dispatch
      (.trainInput (.candidate pendingKey 13)) (authoredState candidate) ∧
    RuleRunner.Step (recordProfile bad) (authoredState candidate) .dispatch
      (.trainInput (.pass pendingKey 3 5)) (authoredState passed) ∧
    RuleRunner.Step (recordProfile bad) (authoredState passed) .dispatch
      (.finalization (.approve pendingKey 13)) (approvedState approved) ∧
    RuleRunner.Step (recordProfile bad) (approvedState approved) .agent
      (.trainInput (.outcome pendingKey .rejected)) (approvedState outcome) := by
  have author : RuleRunner.Step (recordProfile bad) unmanagedCreated .dispatch
      (.trainInput (.implementation pendingKey 3 4)) (authoredState authored) :=
    .trainInput _ (.accept (e := .implementation pendingKey 3 4) trivial
      (.implementation _ _ _ _ _ rfl (by intro impossible; cases impossible))) (by intro _ h; cases h)
  have propose : RuleRunner.Step (recordProfile bad) (authoredState authored) .dispatch
      (.trainInput (.candidate pendingKey 13)) (authoredState candidate) :=
    .trainInput _ (.accept (e := .candidate pendingKey 13) trivial
      (.candidate _ _ _ _ rfl)) (by intro _ h; cases h)
  have pass : RuleRunner.Step (recordProfile bad) (authoredState candidate) .dispatch
      (.trainInput (.pass pendingKey 3 5)) (authoredState passed) :=
    .trainInput _ (.accept (e := .pass pendingKey 3 5) trivial
      (.pass _ _ _ _ _ ⟨4, implementer⟩ (by intro impossible; cases impossible))) (by intro _ h; cases h)
  have allowed : passed.approvalEvidence pendingKey (decide ((recordProfile bad).fleet = .acceptsSelfPass)) := by
    cases bad <;> exact (NativeFinalization.State.originalApprovalEvidence _ _).mpr witnessedPass
  have accept : RuleRunner.Step (recordProfile bad) (authoredState passed) .dispatch
      (.finalization (.approve pendingKey 13)) (approvedState approved) :=
    .finalization _ (event := .approve pendingKey 13) trivial
      (.approve passed unmanagedCreated.fleet pendingKey 13 originIssue rfl rfl rfl rfl
        (by intro impossible; cases impossible) allowed) (by intro _ h; cases h)
  exact ⟨author, propose, pass, accept,
    .trainInput _ (.accept (e := .outcome pendingKey .rejected) trivial
      (.outcome _ _ _ _ rfl)) (by intro _ h; cases h)⟩

private theorem handlerEnabled :
    NativeDuties.Step (approvedState outcome).native.duties approvedFleet outcome .dispatch
      (.finalized pendingKey .rejected 1) dutyRow finalFleet recorded :=
  .finalized _ _ _ _ _ _ approvedIssue _ _ rfl
    (.record _ _ _ _ _ rfl rfl rfl) ⟨rfl, rfl⟩

theorem lostRecordNativeFork :
    RuleRunner.Step Original (approvedState outcome) .dispatch
      (.duties (.finalized pendingKey .rejected 1)) recordedState ∧
    RuleRunner.Step lostRecordRules (approvedState outcome) .dispatch
      (.duties (.finalized pendingKey .rejected 1)) (approvedState outcome) :=
  let together := exactFinalizationRecordOrStutter handlerEnabled (by intro _ h; cases h)
  ⟨together.1, together.2.1⟩

#print axioms lostRecordNativeFork
#print axioms noFinalizationReceiptBreaksTrain

private def publishedTrain : NativeFinalization.State :=
  { recorded with published := put recorded.published pendingKey (some .rejected) }
private def publishedState : RuleRunner.State :=
  { recordedState with native := { recordedState.native with finalization := publishedTrain } }
private def finished (bad : Bool) : RuleRunner.State :=
  if bad then approvedState outcome else publishedState

private def owedFrame (bad : Bool) (now : Nat) : QuietTail.Frame :=
  let s := finished bad
  let w := world s
  { merge := s.merge
    limits := {}
    now
    release := 0
    issues := w.dispatch.issues
    unmanaged := by
      intro i x read
      have rows : w.dispatch.issues = put (put (fun _ => none) 0 (some originIssue)) 0 (some approvedIssue) := by
        cases bad <;> rfl
      rw [rows] at read
      by_cases here : i = 0
      · subst i
        have same : approvedIssue = x := Option.some.inj read
        subst x
        rfl
      · simp [put, here] at read
    parents := w.dispatch.parents
    noParent := by
      intro i
      have rows : w.dispatch.parents = put (fun _ => none) 0 (none : Option IssueId) := by cases bad <;> rfl
      rw [rows]
      simp [put]
    creationOrdinals := w.dispatch.creationOrdinals
    nextCreationOrdinal := w.dispatch.nextCreationOrdinal
    obligations := w.dispatch.obligations
    sources := s.native.duties.sources
    choice := ⟨s.native.choice, by
      intro key since present
      cases bad
      · rcases present with ⟨impossible, _⟩ | ⟨ready, _, _, _⟩
        · exact impossible
        · obtain ⟨_, id, absent, _⟩ := ready
          cases absent
      · exact present⟩
    finalization := s.native.finalization
    pendingRecord := if bad then some (pendingKey, .rejected) else none
    outcomesRecorded := by
      intro key result read
      have outcomes : s.native.finalization.outcomes = put (fun _ => none) pendingKey (some .rejected) := by
        cases bad <;> rfl
      rw [outcomes] at read
      by_cases same : key = pendingKey
      · subst key
        change some NativeFinalization.Result.rejected = some result at read
        cases read
        cases bad
        · exact Or.inl (by intro missing; cases missing)
        · exact Or.inr rfl
      · change put (fun _ => none) pendingKey (some .rejected) key = some result at read
        simp [put, same] at read
    recordsPublished := by
      intro key result read
      cases bad
      · change put (fun _ => none) pendingKey (some .rejected) key = some result at read
        by_cases same : key = pendingKey
        · subst key
          intro missing
          cases missing
        · simp [put, same] at read
      · cases read }

private def whenReady (now : Nat) : RuleRunner.State := (owedFrame true now).state
private theorem badFork (now : Nat) :
    RuleRunner.Step lostRecordRules (whenReady now) .dispatch
      (.duties (.finalized pendingKey .rejected 1)) (whenReady now) := by
  let s := whenReady now
  have underlying : NativeDuties.Step s.native.duties s.fleet s.native.finalization .dispatch
      (.finalized pendingKey .rejected 1) dutyRow (NativeDuties.openOwed s.fleet ⟨0, 0⟩ 1) recorded :=
    .finalized _ _ _ _ _ _ approvedIssue _ _ rfl
      (.record _ _ _ _ _ rfl rfl rfl) ⟨rfl, rfl⟩
  exact .dropFinalization _ _ _ _ rfl underlying

private def samples (bad : Bool) : Nat → RuleRunner.State
  | 0 => emptyConfigured
  | 1 => unmanagedCreated
  | 2 => authoredState authored
  | 3 => authoredState candidate
  | 4 => authoredState passed
  | 5 => approvedState approved
  | 6 => approvedState outcome
  | n + 7 => if bad then whenReady ((n + 1) / 2)
      else if n = 0 then recordedState else (owedFrame false (n - 1)).state

private def labels (bad : Bool) : Nat → RuleRunner.Event
  | 0 => .fleet (.base (.engine (.engine (.create 0))))
  | 1 => .trainInput (.implementation pendingKey 3 4)
  | 2 => .trainInput (.candidate pendingKey 13)
  | 3 => .trainInput (.pass pendingKey 3 5)
  | 4 => .finalization (.approve pendingKey 13)
  | 5 => .trainInput (.outcome pendingKey .rejected)
  | 6 => .duties (.finalized pendingKey .rejected 1)
  | n + 7 => if bad then
        if (n + 1) % 2 = 0 then .duties (.finalized pendingKey .rejected 1) else .fleet .tick
      else if n = 0 then .finalization (.publish pendingKey .rejected) else .fleet .tick

private def owners (bad : Bool) : Nat → Part
  | 5 => .agent
  | n + 7 => if bad then if (n + 1) % 2 = 0 then .dispatch else .daemon
      else if n = 0 then .dispatch else .daemon
  | _ => .dispatch

private theorem owedTick (bad : Bool) (k : Nat) :
    RuleRunner.Step (recordProfile bad) (owedFrame bad k).state .daemon (.fleet .tick)
      (owedFrame bad (k + 1)).state := by
  cases bad
  · exact (owedFrame false k).tick Original
  · exact (owedFrame true k).tick lostRecordRules

private theorem tapeStep (bad : Bool) (n : Nat) :
    RuleRunner.Step (recordProfile bad) (samples bad n) (owners bad n) (labels bad n) (samples bad (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | n
  · exact configuredCreateUnmanaged _
  · exact (trainTapeSteps bad).1
  · exact (trainTapeSteps bad).2.1
  · exact (trainTapeSteps bad).2.2.1
  · exact (trainTapeSteps bad).2.2.2.1
  · exact (trainTapeSteps bad).2.2.2.2
  · cases bad
    · exact lostRecordNativeFork.1
    · exact lostRecordNativeFork.2
  · cases bad
    · cases n with
      | zero =>
        exact .finalization _ (event := .publish pendingKey .rejected) trivial
          (.publish _ _ _ _ rfl rfl) (by intro _ h; cases h)
      | succ k =>
        change RuleRunner.Step (recordProfile false) (owedFrame false k).state .daemon (.fleet .tick)
          (owedFrame false (k + 1)).state
        exact owedTick false k
    · by_cases even : (n + 1) % 2 = 0
      · have unchanged : (n + 1 + 1) / 2 = (n + 1) / 2 := by omega
        simpa only [samples, owners, labels, recordProfile, ite_true, even, unchanged, Nat.add_assoc] using
          badFork ((n + 1) / 2)
      · have later : (n + 1 + 1) / 2 = (n + 1) / 2 + 1 := by omega
        simpa only [samples, owners, labels, ite_true, even, ite_false, later, Nat.add_assoc, whenReady] using
          owedTick true ((n + 1) / 2)

#print axioms tapeStep

private def run (bad : Bool) : Runner (recordProfile bad) where
  state := samples bad
  owner := owners bad
  event := labels bad
  sender := fun _ => {}
  senderEvent := fun _ => none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    have normal : (samples bad n).native.pendingInput = none := by
      rcases n with _ | _ | _ | _ | _ | _ | _ | n <;> cases bad <;> try rfl
      change (if n = 0 then recordedState else (owedFrame false (n - 1)).state).native.pendingInput = none
      split <;> rfl
    exact ⟨tapeStep bad n, rfl, Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, normal]))⟩

private def script : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.implementation 0 7 11 3 4)
  | 2 => some (.trainCandidate 0 7 11 13)
  | 3 => some (.pass 0 7 11 3 5)
  | 5 => some (.trainResult 0 7 11 .rejected)
  | _ => none
private def input : InputTrace :=
  { script, arrival := fun n => if (script n).isSome then some n else none, limits := {} }

@[simp] private theorem atInput (n : Nat) : input.at n = script n := by
  unfold InputTrace.at input
  cases known : script n <;> simp [known]

private theorem arrivalIndex (n i : Nat) (found : input.arrival n = some i) : n = i := by
  change (if (script n).isSome then some n else none) = some i at found
  split at found
  · exact Option.some.inj found
  · cases found

private theorem boot (bad : Bool) : Boots (run bad) := by
  refine ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro _ absent
    cases absent
  · intro _ absent
    cases absent

private theorem fits (bad : Bool) : FitsInputs (run bad) input := by
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?delivered, ?listed, ?ordered, rfl⟩
  case delivered =>
    intro index entry scripted _
    change script index = some entry at scripted
    exact ⟨index, by simp [input, scripted]⟩
  case listed =>
    intro n index arrived
    have equal := arrivalIndex n index arrived
    subst index
    change (if (script n).isSome then some n else none) = some n at arrived
    cases given : script n with
    | none => simp [given] at arrived
    | some e => simp [input, given]
  case ordered =>
    intro n m i j before atN atM
    rw [← arrivalIndex n i atN, ← arrivalIndex m j atM]
    exact before
  all_goals
    intro n
    rcases n with _ | _ | _ | _ | _ | _ | _ | n <;> cases bad
    all_goals try (by_cases h : n = 0 <;> by_cases hp : (n + 1) % 2 = 0)
    all_goals
      simp [run, labels, owners, script, Seen, timedEvent, RuleRunner.Event.capturedFleet, nativeInputAt,
        Input.isNativeIntake, DispatchCommand, pendingKey, TrainResult.ofNative, NativeDuties.Event.timedEvent, *]
  all_goals rintro e typed rfl; exact typed

private theorem causal (bad : Bool) : CausalInputs (run bad) input := by
  refine ⟨fits bad, ?_, ?_, ?_⟩ <;> intro n <;>
    rcases n with _ | _ | _ | _ | _ | _ | _ | n <;> cases bad <;>
    first
    | solve | simp [run, labels, script]
    | by_cases h : n = 0 <;> by_cases hp : (n + 1) % 2 = 0 <;> simp [run, labels, h, hp]

private theorem clock (bad : Bool) : ClockRuns (run bad) := by
  intro n due
  cases bad
  · refine ⟨max n due + 8, by omega, ?_⟩
    change due ≤ max n due
    omega
  · refine ⟨2 * max n due + 8, by omega, ?_⟩
    change due ≤ (2 * max n due + 2) / 2
    omega

private theorem operator (bad : Bool) : ReleaseOperatorService (run bad) := by
  intro n ep impossible
  rcases n with _ | _ | _ | _ | _ | _ | _ | n <;> cases bad <;> try cases impossible
  change (if n = 0 then recordedState else (owedFrame false (n - 1)).state).fleet.fleet.release = _ at impossible
  split at impossible <;> cases impossible

private theorem goodFrames (n : Nat) (late : 8 ≤ n) :
    ∃ f : QuietTail.Frame, (run false).state n = f.state ∧ (run false).sender n = {} ∧ f.pendingRecord = none := by
  rw [← Nat.sub_add_cancel late]
  exact ⟨owedFrame false (n - 8), rfl, rfl, rfl⟩

private theorem badFrames (n : Nat) (late : 7 ≤ n) :
    ∃ f : QuietTail.Frame, (run true).state n = f.state ∧ (run true).sender n = {} ∧
      QuietTail.ServesPending (run true) n f := by
  have atN : n = (n - 7) + 7 := by omega
  let now := ((n - 7) + 1) / 2
  refine ⟨owedFrame true now, ?_, rfl, ?_⟩
  · change samples true n = (owedFrame true now).state
    rw [congrArg (samples true) atN]
    rfl
  · intro key result pending
    change some (pendingKey, NativeFinalization.Result.rejected) = some (key, result) at pending
    cases pending
    refine ⟨(2 * n + 1) + 7, by omega, ?_, ⟨1, ?_⟩⟩
    · change (if (2 * n + 1 + 1) % 2 = 0 then Part.dispatch else .daemon) = .dispatch
      split <;> first | rfl | omega
    · change (if (2 * n + 1 + 1) % 2 = 0 then RuleRunner.Event.duties (.finalized pendingKey .rejected 1)
        else .fleet .tick) = _
      split <;> first | rfl | omega

private theorem temporal (bad : Bool) : Temporal (run bad) := by
  cases bad
  · exact QuietTail.temporal (variant := .original) (r := run false) (cut := 8) goodFrames (clock false) (operator false)
  · exact QuietTail.temporalWithRecords (variant := .lostRecord) (r := run true) (cut := 7) badFrames (clock true) (operator true)

private theorem available (bad : Bool) : TrainAvailable (project (run bad) input) := by
  intro n issue pr rev approval
  obtain ⟨check, selected, _⟩ := approval
  have atFour : n = 4 := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | n
    · cases selected
    · cases selected
    · cases selected
    · cases selected
    · rfl
    · cases selected
    · cases selected
    cases bad
    · change (if n = 0 then RuleRunner.Event.finalization (.publish pendingKey .rejected) else .fleet .tick) = _ at selected
      split at selected <;> cases selected
    · change (if (n + 1) % 2 = 0 then RuleRunner.Event.duties (.finalized pendingKey .rejected 1) else .fleet .tick) = _ at selected
      split at selected <;> cases selected
  subst n
  change RuleRunner.Event.finalization (.approve pendingKey 13) =
    .finalization (.approve ⟨issue, pr, rev⟩ check) at selected
  cases selected
  exact ⟨5, by decide, .rejected, rfl⟩

private theorem neverRecorded (n : Nat) (outcome : TrainResult) :
    ¬ (project (run true) input).finalizedRecorded n 0 7 11 outcome := by
  rintro ⟨_, _, _, impossible⟩
  rcases n with _ | _ | _ | _ | _ | _ | _ | n <;> cases impossible

theorem lostFinalizationControl : r12_05_lostFinalization lostRecordRules := by
  unfold r12_05_lostFinalization ExactControl
  have originalApproval : (project (run false) input).trainApproved 4 0 7 11 := ⟨13, rfl, rfl, rfl⟩
  have mutantApproval : (project (run true) input).trainApproved 4 0 7 11 := ⟨13, rfl, rfl, rfl⟩
  refine ⟨fleetOnlyFault .dropsFinalizationRecord (by decide), originalOpaqueTrain,
    run false, run true, input, input, 4, ⟨0, 7, 11⟩,
    boot false, boot true, causal false, causal true, rfl,
    ⟨rfl, rfl, fun _ _ => rfl, fun _ _ _ _ _ _ => Iff.rfl⟩, ?_, ?_, ?_,
    temporal false, temporal true, ⟨available false, originalApproval⟩, ⟨available true, mutantApproval⟩,
    ⟨6, by decide, .rejected, ⟨1, rfl, rfl, rfl⟩, 7, by decide, rfl, rfl, rfl⟩,
    fun m _ result => Or.inl (neverRecorded m result),
    originalOpaqueTrain _ _ (boot false) (causal false) (temporal false),
    lostRecordBreaksOpaqueTrain (available true) mutantApproval
      (fun m _ result => neverRecorded m result)⟩
  · refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> intros <;> rfl
  · intro n before
    rcases n with _ | (_ | (_ | (_ | (_ | n)))) <;> first | exact ⟨rfl, rfl⟩ | omega
  · intro n before
    rcases n with _ | (_ | (_ | (_ | n))) <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

#print axioms lostFinalizationControl

end Engine.V7.Contracts.Proofs.R12a
