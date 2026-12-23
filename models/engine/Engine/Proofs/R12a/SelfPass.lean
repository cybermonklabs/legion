import Engine.Proofs.R12a.ForeignRank

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 TimedFleet

private def key : NativeFinalization.DeliveryKey := ⟨0, 7, 11⟩
private def issue : Issue := { row := ⟨.todo, false, ⟨0, 0⟩⟩ }
private def approvedIssue : Issue := { issue with closeBasis := { issue.closeBasis with
  results := put issue.closeBasis.results ⟨13, 11⟩ (some .holds) } }
private def authored := ({} : NativeFinalization.State).addImplementer key 3 4
private def candidate := { authored with candidates := put authored.candidates key (some 13) }
private def selfPassed := candidate.setPass key 3 4 (some ())
private def selfApproved := { selfPassed with approvals := put selfPassed.approvals key (some 13) }

private theorem authoredByFour : authored.isImplementer key 3 4 := by
  change 4 ∈ [4]
  exact List.mem_cons_self ..

private def trainFrame (row : Issue) (unmanaged : row.row.managed = false) (train : NativeFinalization.State)
    (emptyOutcome : ∀ k r, train.outcomes k = some r → False)
    (emptyRecorded : ∀ k r, train.recorded k = some r → False) (now : Nat)
    (prior : Table IssueId Issue := fun _ => none)
    (priorUnmanaged : ∀ i x, prior i = some x → x.row.managed = false := by
      intro _ _ missing
      cases missing) : QuietTail.Frame :=
  { merge := unmanagedCreated.merge
    limits := {}
    now
    release := 0
    issues := put prior 0 (some row)
    unmanaged := by
      intro i x read
      by_cases root : i = 0
      · subst i
        have equal : row = x := Option.some.inj read
        subst x
        exact unmanaged
      · exact priorUnmanaged i x (by simpa [put, root] using read)
    parents := put (fun _ => none) 0 none
    noParent := by intro i; simp [put]
    creationOrdinals := put (fun _ => none) 0 (some 0)
    nextCreationOrdinal := 1
    finalization := train
    outcomesRecorded := fun k r recorded => (emptyOutcome k r recorded).elim
    recordsPublished := fun k r recorded => (emptyRecorded k r recorded).elim }

private def beforeFork (train : NativeFinalization.State) : RuleRunner.State :=
  { unmanagedCreated with native := { unmanagedCreated.native with finalization := train } }

private def policy (bad : Bool) : Rules := if bad then QuietTail.Variant.selfPass.rules else Original

private def ending (bad : Bool) (now : Nat) : QuietTail.Frame :=
  if bad then trainFrame approvedIssue rfl selfApproved (fun _ _ h => by cases h) (fun _ _ h => by cases h) now
      (world unmanagedCreated).dispatch.issues (by
        intro i x seen
        change put (fun _ => none) 0 (some issue) i = some x at seen
        by_cases same : i = 0
        · subst i
          have identified : issue = x := Option.some.inj seen
          subst x
          rfl
        · simp [put, same] at seen)
  else trainFrame issue rfl selfPassed (fun _ _ h => by cases h) (fun _ _ h => by cases h) (now + 1)

private def state (bad : Bool) : Nat → RuleRunner.State
  | 0 => emptyConfigured
  | 1 => unmanagedCreated
  | 2 => beforeFork authored
  | 3 => beforeFork candidate
  | 4 => beforeFork selfPassed
  | n + 5 => (ending bad n).state

private def event (bad : Bool) : Nat → RuleRunner.Event
  | 0 => .fleet (.base (.engine (.engine (.create 0))))
  | 1 => .trainInput (.implementation key 3 4)
  | 2 => .trainInput (.candidate key 13)
  | 3 => .trainInput (.pass key 3 4)
  | 4 => if bad then .finalization (.approve key 13) else .fleet .tick
  | _ => .fleet .tick

private def owner (bad : Bool) : Nat → Part
  | 0 | 1 | 2 | 3 => .dispatch
  | 4 => if bad then .dispatch else .daemon
  | _ => .daemon

private theorem onlyTask (task : Nat) (required : selfPassed.required key task) : task = 3 := by
  obtain ⟨who, member⟩ := required
  by_cases same : task = 3
  · exact same
  · simp [NativeFinalization.State.isImplementer, selfPassed, candidate, authored, NativeFinalization.State.setPass,
      NativeFinalization.State.addImplementer, put, NativeFinalization.TaskKey.mk.injEq, same] at member

private theorem steps (bad : Bool) (n : Nat) :
    RuleRunner.Step (policy bad) (state bad n) (owner bad n) (event bad n) (state bad (n + 1)) := by
  rcases n with _ | (_ | (_ | (_ | (_ | n))))
  · exact configuredCreateUnmanaged _
  · refine .trainInput unmanagedCreated (.accept (e := .implementation key 3 4) trivial ?_)
      (by intro _ missing; cases missing)
    exact .implementation {} unmanagedCreated.fleet key 3 4 rfl (by intro absent; cases absent)
  · exact .trainInput (beforeFork authored) (.accept (e := .candidate key 13) trivial
      (.candidate authored unmanagedCreated.fleet key 13 rfl)) (by intro _ missing; cases missing)
  · exact .trainInput (beforeFork candidate) (.accept (e := .pass key 3 4) trivial
      (.pass candidate unmanagedCreated.fleet key 3 4 ⟨4, authoredByFour⟩
        (by intro present; cases present))) (by intro _ missing; cases missing)
  · cases bad
    · exact (trainFrame issue rfl selfPassed (fun _ _ h => by cases h) (fun _ _ h => by cases h) 0).tick Original
    · have evidence : selfPassed.approvalEvidence key true := by
        refine ⟨⟨3, 4, authoredByFour⟩, ?_⟩
        intro task required
        rw [onlyTask task required]
        exact ⟨4, rfl, Or.inl rfl⟩
      exact .finalization (beforeFork selfPassed) (event := .approve key 13) trivial
        (.approve selfPassed unmanagedCreated.fleet key 13 issue rfl rfl rfl rfl
          (by intro holds; cases holds) evidence) (by intro _ missing; cases missing)
  · cases bad
    · exact (ending false n).tick Original
    · exact (ending true n).tick (policy true)

private def run (bad : Bool) : Runner (policy bad) where
  state := state bad
  owner := owner bad
  event := event bad
  sender _ := {}
  senderEvent _ := none
  valid n := by
    have empty : (state bad n).native.pendingInput = none := by
      rcases n with _ | (_ | (_ | (_ | (_ | n)))) <;> cases bad <;> rfl
    simp only [Nat.not_lt_zero, ite_false]
    exact ⟨steps bad n, rfl, Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, empty]))⟩

private theorem boot (bad : Bool) : Boots (run bad) := by
  refine ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro _ missing
    cases missing
  · intro _ missing
    cases missing

private def script : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.implementation 0 7 11 3 4)
  | 2 => some (.trainCandidate 0 7 11 13)
  | 3 => some (.pass 0 7 11 3 4)
  | _ => none
private def input : InputTrace := { script, arrival := fun n => if (script n).isSome then some n else none, limits := {} }

@[simp] private theorem atInput (n : Nat) : input.at n = script n := by
  unfold InputTrace.at input
  cases known : script n <;> simp [known]

private theorem arrivalIdentity (n index : Nat) (found : input.arrival n = some index) : n = index := by
  change (if (script n).isSome then some n else none) = some index at found
  split at found
  · exact Option.some.inj found
  · cases found

private theorem fits (bad : Bool) : FitsInputs (run bad) input := by
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?delivered, ?listed, ?ordered, rfl⟩
  case delivered =>
    intro index entry scripted _
    change script index = some entry at scripted
    exact ⟨index, by simp [input, scripted]⟩
  case listed =>
    intro n index arrived
    have equal := arrivalIdentity n index arrived
    subst index
    change (if (script n).isSome then some n else none) = some n at arrived
    cases given : script n with
    | none => simp [given] at arrived
    | some e => simp [input, given]
  case ordered =>
    intro n m i j before atN atM
    rw [← arrivalIdentity n i atN, ← arrivalIdentity m j atM]
    exact before
  all_goals
    intro n
    rcases n with _ | (_ | (_ | (_ | (_ | _)))) <;> cases bad <;>
      simp [run, event, owner, script, Seen, timedEvent, RuleRunner.Event.capturedFleet, nativeInputAt,
        Input.isNativeIntake, DispatchCommand, key]
  all_goals rintro e typed rfl; exact typed

private theorem causal (bad : Bool) : CausalInputs (run bad) input := by
  refine ⟨fits bad, ?_, ?_, ?_⟩
  all_goals
    intro n
    rcases n with _ | (_ | (_ | (_ | (_ | _)))) <;> cases bad <;> simp [run, event, script]

private theorem clock (bad : Bool) : ClockRuns (run bad) := by
  intro n due
  refine ⟨max n due + 5, by omega, ?_⟩
  cases bad
  · change due ≤ max n due + 1
    omega
  · change due ≤ max n due
    omega

private theorem operator (bad : Bool) : ReleaseOperatorService (run bad) := by
  intro n ep impossible
  rcases n with _ | (_ | (_ | (_ | (_ | n)))) <;> cases bad <;> cases impossible

private theorem frames (bad : Bool) (n : Nat) (late : 5 ≤ n) :
    ∃ f : QuietTail.Frame, (run bad).state n = f.state ∧ (run bad).sender n = {} ∧ f.pendingRecord = none := by
  rw [← Nat.sub_add_cancel late]
  exact ⟨ending bad (n - 5), rfl, rfl, by cases bad <;> rfl⟩

private theorem temporal (bad : Bool) : Temporal (run bad) := by
  cases bad
  · exact QuietTail.temporal (variant := .original) (r := run false) (cut := 5)
      (frames false) (clock false) (operator false)
  · exact QuietTail.temporal (variant := .selfPass) (r := run true) (cut := 5)
      (frames true) (clock true) (operator true)

private theorem passIsAuthor (bad : Bool) (who : Nat) (standing : (project (run bad) input).taskPass 4 0 7 11 3 who) :
    (project (run bad) input).taskImplementer 0 7 11 3 who := by
  have pass : selfPassed.hasPass key 3 who := by cases bad <;> exact standing
  have exactAuthor : who = 4 := by
    by_cases equal : who = 4
    · exact equal
    · simp [NativeFinalization.State.hasPass, selfPassed, NativeFinalization.State.setPass,
        candidate, authored, NativeFinalization.State.addImplementer, put, equal] at pass
  subst who
  exact ⟨2, authoredByFour⟩

theorem selfPassControlOfTrain (original : CertifiedOriginal Temporal OpaqueTrain) :
    r12_05_selfPass { fleet := .acceptsSelfPass } := by
  unfold r12_05_selfPass ExactControl
  have accepted : (project (run true) input).trainApproved 4 0 7 11 := ⟨13, rfl, rfl, rfl⟩
  refine ⟨fleetOnlyFault .acceptsSelfPass (by decide), original,
    run false, run true, input, input, 4, (⟨0, 7, 11⟩, 3), boot false, boot true, causal false, causal true,
    rfl, ?_, ?_, ?_, ?_, temporal false, temporal true,
    ⟨⟨4, 2, authoredByFour⟩, ⟨4, rfl⟩, passIsAuthor false⟩,
    ⟨⟨4, 2, authoredByFour⟩, ⟨4, rfl⟩, passIsAuthor true⟩,
    ?_, accepted, original _ input (boot false) (causal false) (temporal false), ?_⟩
  · exact ⟨rfl, rfl, fun _ _ => rfl, fun impossible => by cases impossible⟩
  · refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> intros <;> rfl
  · intro n before
    rcases n with _ | (_ | (_ | (_ | (_ | n)))) <;> first | exact ⟨rfl, rfl⟩ | omega
  · intro n before
    rcases n with _ | (_ | (_ | (_ | n))) <;> first | exact ⟨rfl, rfl, rfl⟩ | omega
  · rintro ⟨_, bad, _⟩
    cases bad
  · exact selfApprovalBreaksOpaqueTrain accepted ⟨4, 2, authoredByFour⟩ (passIsAuthor true)

#print axioms selfPassControlOfTrain

end Engine.V7.Contracts.Proofs.R12a
