import Engine.Proofs.R12a.Row05SelfPass

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 TimedFleet

inductive WrongCreditCase where
  | rejected | outside | revision

def WrongCreditCase.profile : WrongCreditCase → TrainTail.Variant
  | .rejected => .rejectedCredit
  | .outside => .outsideCredit
  | .revision => .oldCredit

def WrongCreditCase.result : WrongCreditCase → TrainResult
  | .rejected => .rejected
  | .outside => .landedOutsideProtected
  | .revision => .landedProtected

def WrongCreditCase.wrongRevision : WrongCreditCase → Bool
  | .revision => true
  | _ => false

private def issueRow : Issue := { row := ⟨.todo, false, ⟨0, 0⟩⟩ }
private def chosen : NativeFinalization.DeliveryKey := ⟨0, 7, 11⟩
private def observed (c : WrongCreditCase) : NativeFinalization.DeliveryKey :=
  if c.wrongRevision then ⟨0, 7, 10⟩ else chosen
private def policy (c : WrongCreditCase) (bad : Bool) : Rules := if bad then c.profile.rules else Original

private def selectedState : RuleRunner.State :=
  let s := unmanagedCreated
  let train := s.native.finalization
  { s with fleet := NativeFinalization.selectFleet train s.fleet chosen issueRow
           native := { s.native with finalization := { train with selected := put train.selected (0, 7) (some 11) } } }
private def observedState (c : WrongCreditCase) : RuleRunner.State :=
  let s := selectedState
  let train := s.native.finalization
  { s with native := { s.native with finalization := { train with
    outcomes := put train.outcomes (observed c) (some c.result.native) } } }
private def selectedRow : Issue := { issueRow with closeBasis := { issueRow.closeBasis with
  deliveryResults := put issueRow.closeBasis.deliveryResults 7 none } }
private def ordinaryRecord (c : WrongCreditCase) : TimedFleet.State :=
  let s := observedState c
  NativeFinalization.recordFleet s.native.finalization s.fleet (observed c) selectedRow c.result.native
private def recordedTrain (c : WrongCreditCase) : NativeFinalization.State :=
  let train := (observedState c).native.finalization
  { train with recorded := put train.recorded (observed c) (some c.result.native) }
private def owedFleet (c : WrongCreditCase) : TimedFleet.State :=
  NativeDuties.openOwed (ordinaryRecord c) ⟨0, 0⟩ 1
private def owedState (c : WrongCreditCase) (bad : Bool) : RuleRunner.State :=
  let s := observedState c
  let f := owedFleet c
  let after := if bad then NativeFinalization.withDelivery f (observed c)
      ((world { s with fleet := f }).dispatch.issues 0 |>.getD selectedRow) (some .landedProtected) else f
  { s with fleet := after
           native := { s.native with
             duties := s.native.duties.markSource (.finalized (observed c) c.result.native) ⟨0, 0⟩ 1
             finalization := recordedTrain c
             choice := s.native.captureChoice s.fleet after } }
private def finalState (c : WrongCreditCase) (bad : Bool) : RuleRunner.State :=
  let s := owedState c bad
  let train := s.native.finalization
  { s with native := { s.native with finalization := { train with
    published := put train.published (observed c) (some c.result.native) } } }

private theorem ordinaryEffect (c : WrongCreditCase) :
    NativeDuties.Step (observedState c).native.duties (observedState c).fleet
      (observedState c).native.finalization .dispatch (.finalized (observed c) c.result.native 1)
      (owedState c false).native.duties (owedFleet c) (recordedTrain c) := by
  cases c <;> exact .finalized _ _ _ _ _ _ selectedRow _ _ rfl (.record _ _ _ _ _ rfl rfl rfl) ⟨rfl, rfl⟩

private theorem wrongFault (c : WrongCreditCase) :
    (policy c true).creditsWrongDelivery (observedState c) (observed c) c.result.native := by
  cases c
  · exact Or.inl ⟨rfl, rfl, rfl⟩
  · exact Or.inr (Or.inl ⟨rfl, rfl, rfl⟩)
  · exact Or.inr (Or.inr ⟨rfl, rfl, 11, rfl, by decide⟩)

private theorem selectedAndObservedSteps (c : WrongCreditCase) (bad : Bool) :
    RuleRunner.Step (policy c bad) unmanagedCreated .dispatch (.trainInput (.select chosen)) selectedState ∧
    RuleRunner.Step (policy c bad) selectedState .agent (.trainInput (.outcome (observed c) c.result.native)) (observedState c) := by
  exact ⟨.trainInput _ (.accept (e := .select chosen) trivial (.select _ _ _ _ rfl (by intro h; cases h)))
      (by intro _ h; cases h), .trainInput _ (.accept (e := .outcome (observed c) c.result.native) trivial
        (.outcome _ _ _ _ rfl)) (by intro _ h; cases h)⟩

private theorem recordedStep (c : WrongCreditCase) (bad : Bool) :
    RuleRunner.Step (policy c bad) (observedState c) .dispatch
      (.duties (.finalized (observed c) c.result.native 1)) (owedState c bad) := by
  cases bad
  · exact .duties _ (event := .finalized (observed c) c.result.native 1) trivial
      (ordinaryEffect c) (by intro _ h; cases h)
  · let s := observedState c
    let f := owedFleet c
    let x := (world { s with fleet := f }).dispatch.issues 0 |>.getD selectedRow
    have found : NativeFinalization.issueAt f (observed c).issue = some x := by cases c <;> rfl
    exact .creditWrongDelivery _ _ _ _ x (wrongFault c) (ordinaryEffect c) found (by intro _ h; cases h)

private theorem publishStep (c : WrongCreditCase) (bad : Bool) :
    RuleRunner.Step (policy c bad) (owedState c bad) .dispatch
      (.finalization (.publish (observed c) c.result.native)) (finalState c bad) := by
  exact .finalization _ (event := .publish (observed c) c.result.native) trivial
    (.publish _ _ _ _ (by cases c <;> rfl) rfl) (by intro _ h; cases h)

private def state (c : WrongCreditCase) (bad : Bool) : Nat → RuleRunner.State
  | 0 => emptyConfigured
  | 1 => unmanagedCreated
  | 2 => selectedState
  | 3 => observedState c
  | 4 => owedState c bad
  | n + 5 => let s := finalState c bad; { s with fleet := { s.fleet with now := n } }

private def owner : Nat → Part
  | 2 => .agent
  | 0 | 1 | 3 | 4 => .dispatch
  | _ => .daemon

private def event (c : WrongCreditCase) : Nat → RuleRunner.Event
  | 0 => .fleet (.base (.engine (.engine (.create 0))))
  | 1 => .trainInput (.select chosen)
  | 2 => .trainInput (.outcome (observed c) c.result.native)
  | 3 => .duties (.finalized (observed c) c.result.native 1)
  | 4 => .finalization (.publish (observed c) c.result.native)
  | _ => .fleet .tick

/-- The three faults preserve the real external outcome and alter only
protected delivery credit on its actual native recording edge. -/
theorem wrongCreditPrefixStep (c : WrongCreditCase) (bad : Bool) (n : Nat) (before : n < 5) :
    ComposedStep (policy c bad) (state c bad n) {} (owner n) (event c n) none (state c bad (n + 1)) {} := by
  refine ⟨?_, rfl, ?_⟩
  · rcases n with _ | (_ | (_ | (_ | (_ | n))))
    · exact configuredCreateUnmanaged _
    · exact (selectedAndObservedSteps c bad).1
    · exact (selectedAndObservedSteps c bad).2
    · exact recordedStep c bad
    · cases c <;> cases bad <;> exact publishStep _ _
    · omega
  · apply TrainTail.ordinaryUrgency (by cases c <;> cases bad <;> decide)
    rcases n with _ | _ | _ | _ | _ | n <;> first | (cases c <;> cases bad <;> rfl) | omega

#print axioms wrongCreditPrefixStep

private theorem noneExceptObserved (c : WrongCreditCase) (bad : Bool) (key : NativeFinalization.DeliveryKey)
    (h : (finalState c bad).native.finalization.outcomes key ≠ none) : key = observed c := by
  by_cases same : key = observed c
  · exact same
  · exact (h (by change put (fun _ => none) (observed c) (some c.result.native) key = none;
                 simp [put, same])).elim

private def quietFrame (c : WrongCreditCase) (bad : Bool) (now : Nat) : TrainTail.Frame :=
  let s := finalState c bad
  let w := world s
  { merge := s.merge
    limits := {}
    now
    release := 0
    issues := w.dispatch.issues
    unmanaged := by
      intro i x known
      by_cases same : i = 0
      · subst i
        have stored : w.dispatch.issues 0 = some ((w.dispatch.issues 0).getD selectedRow) := by
          cases c <;> cases bad <;> rfl
        have exactRow := Option.some.inj (stored.symm.trans known)
        subst x
        cases c <;> cases bad <;> rfl
      · have absent : w.dispatch.issues i = none := by
          cases c <;> cases bad
          all_goals first
          | (change put (put (put (put (fun _ => none) 0 _) 0 _) 0 _) 0 _ i = none; simp [put, same])
          | (change put (put (put (fun _ => none) 0 _) 0 _) 0 _ i = none; simp [put, same])
          | (change put (put (fun _ => none) 0 _) 0 _ i = none; simp [put, same])
        rw [absent] at known
        cases known
    parents := w.dispatch.parents
    noParent := by
      intro i
      have rows : w.dispatch.parents = put (fun _ => none) 0 (none : Option IssueId) := by
        cases c <;> cases bad <;> rfl
      rw [rows]
      simp [put]
    creationOrdinals := w.dispatch.creationOrdinals
    nextCreationOrdinal := w.dispatch.nextCreationOrdinal
    obligations := w.dispatch.obligations
    sources := s.native.duties.sources
    choice := ⟨s.native.choice, by
      intro key since candidate
      rcases candidate with ⟨prior, _⟩ | ⟨ready, _, _, _⟩
      · exact prior
      · obtain ⟨_, attempt, absent, _⟩ := ready
        cases c <;> cases bad <;> cases absent⟩
    finalization := s.native.finalization
    outcomesRecorded := by
      intro key result recorded
      left
      intro missing
      have nonempty : s.native.finalization.outcomes key ≠ none := by rw [recorded]; intro impossible; cases impossible
      have identified := noneExceptObserved c bad key nonempty
      subst key
      change put (fun _ => none) (observed c) (some c.result.native) (observed c) = none at missing
      simp [put] at missing
    recordsPublished := by
      intro key result recorded missing
      by_cases same : key = observed c
      · subst key
        change put (fun _ => none) (observed c) (some c.result.native) (observed c) = none at missing
        simp [put] at missing
      · change put (fun _ => none) (observed c) (some c.result.native) key = some result at recorded
        simp [put, same] at recorded }

private theorem exactTailState (c : WrongCreditCase) (bad : Bool) (now : Nat) :
    state c bad (now + 5) = (quietFrame c bad now).state := by
  cases c <;> cases bad <;> rfl

private theorem step (c : WrongCreditCase) (bad : Bool) (n : Nat) :
    ComposedStep (policy c bad) (state c bad n) {} (owner n) (event c n) none (state c bad (n + 1)) {} := by
  by_cases early : n < 5
  · exact wrongCreditPrefixStep c bad n early
  · let k := n - 5
    have atN : n = k + 5 := by dsimp [k]; omega
    rw [atN]
    have normal : (state c bad (k + 5)).native.pendingInput = none := by cases c <;> cases bad <;> rfl
    refine ⟨?_, rfl, TrainTail.ordinaryUrgency (by cases c <;> cases bad <;> decide) normal⟩
    have next : k + 5 + 1 = (k + 1) + 5 := by omega
    rw [next, exactTailState, exactTailState]
    exact (quietFrame c bad k).tick (policy c bad)

private def run (c : WrongCreditCase) (bad : Bool) : Runner (policy c bad) where
  state := state c bad
  sender := fun _ => {}
  senderEvent := fun _ => none
  owner := owner
  event := event c
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    exact step c bad n

private theorem clock (c : WrongCreditCase) (bad : Bool) : ClockRuns (run c bad) := by
  intro n due
  refine ⟨max n due + 5, by omega, ?_⟩
  change due ≤ max n due
  omega

private theorem operator (c : WrongCreditCase) (bad : Bool) : ReleaseOperatorService (run c bad) := by
  intro n ep impossible
  rcases n with _ | (_ | (_ | (_ | (_ | n)))) <;> cases c <;> cases bad <;> cases impossible

private theorem frames (c : WrongCreditCase) (bad : Bool) (n : Nat) (late : 5 ≤ n) :
    ∃ f : TrainTail.Frame, (run c bad).state n = f.state ∧ (run c bad).sender n = {} ∧ f.pendingRecord = none := by
  rw [← Nat.sub_add_cancel late]
  exact ⟨quietFrame c bad (n - 5), exactTailState c bad (n - 5), rfl, rfl⟩

private theorem temporal (c : WrongCreditCase) (bad : Bool) : Temporal (run c bad) := by
  cases bad
  · exact TrainTail.temporal (variant := .original) (r := run c false) (cut := 5)
      (frames c false) (clock c false) (operator c false)
  · exact TrainTail.temporal (variant := c.profile) (r := run c true) (cut := 5)
      (frames c true) (clock c true) (operator c true)

#print axioms temporal

private theorem boot (c : WrongCreditCase) (bad : Bool) : Boots (run c bad) := by
  refine ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro _ missing
    cases missing
  · intro _ missing
    cases missing

private def script (c : WrongCreditCase) : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.selectedDelivery 0 7 11)
  | 2 => some (.trainResult 0 7 (observed c).revision c.result)
  | _ => none

private def input (c : WrongCreditCase) : InputTrace :=
  { script := script c, arrival := fun n => if (script c n).isSome then some n else none, limits := {} }

@[simp] private theorem atInput (c : WrongCreditCase) (n : Nat) : (input c).at n = script c n := by
  unfold InputTrace.at input
  cases known : script c n <;> simp [known]

private theorem arrivalIndex (c : WrongCreditCase) (n idx : Nat) (arrived : (input c).arrival n = some idx) :
    n = idx := by
  change (if (script c n).isSome then some n else none) = some idx at arrived
  split at arrived
  · exact Option.some.inj arrived
  · cases arrived

private theorem fits (c : WrongCreditCase) (bad : Bool) : FitsInputs (run c bad) (input c) := by
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?delivered, ?listed, ?ordered, rfl⟩
  case delivered =>
    intro index entry scripted _
    change script c index = some entry at scripted
    exact ⟨index, by simp [input, scripted]⟩
  case listed =>
    intro n index arrived
    have equal := arrivalIndex c n index arrived
    subst index
    change (if (script c n).isSome then some n else none) = some n at arrived
    cases given : script c n with
    | none => simp [given] at arrived
    | some e => simp [input, given]
  case ordered =>
    intro n m i j before atN atM
    rw [← arrivalIndex c n i atN, ← arrivalIndex c m j atM]
    exact before
  all_goals
    intro n
    rcases n with _ | (_ | (_ | (_ | (_ | _)))) <;> cases c <;>
      simp [run, event, owner, script, Seen, timedEvent, RuleRunner.Event.capturedFleet, nativeInputAt,
        Input.isNativeIntake, DispatchCommand, observed, chosen, WrongCreditCase.wrongRevision,
        WrongCreditCase.result, TrainResult.native, TrainResult.ofNative, NativeDuties.Event.timedEvent]
  all_goals rintro e typed rfl; exact typed

private theorem causal (c : WrongCreditCase) (bad : Bool) : CausalInputs (run c bad) (input c) := by
  refine ⟨fits c bad, ?_, ?_, ?_⟩
  all_goals
    intro n
    rcases n with _ | (_ | (_ | (_ | (_ | _)))) <;> simp [run, event, script]

private def probe : TrainProbe := ⟨0, 7, 11⟩

private theorem noDelivery (c : WrongCreditCase) (bad : Bool) (m : Nat) (before : m ≤ 3) :
    (project (run c bad) (input c)).trainOutcome m 0 7 11 ≠ some .landedProtected := by
  rcases m with _ | (_ | (_ | (_ | m)))
  · intro impossible; cases impossible
  · intro impossible; cases impossible
  · cases c <;> intro impossible <;> cases impossible
  · intro impossible; cases impossible
  · omega

private theorem wrongCreditControl (c : WrongCreditCase) :
    WrongTrainCredit c.profile.rules c.result c.wrongRevision := by
  unfold WrongTrainCredit ExactControl
  let good := run c false
  let bad := run c true
  let sharedInput := input c
  have counted : Credited bad (project bad sharedInput) 3 probe := by
    cases c <;> exact ⟨⟨_, rfl, rfl⟩, rfl⟩
  refine ⟨fleetOnlyFault c.profile.fleet (by cases c <;> decide), originalOpaqueTrain,
    good, bad, sharedInput, sharedInput, 3, probe, boot c false, boot c true, causal c false, causal c true,
    rfl, ?_, ?_, ?_, ?_, temporal c false, temporal c true, ?_, ?_, ?_, counted,
    originalOpaqueTrain good sharedInput (boot c false) (causal c false) (temporal c false), ?_⟩
  · exact ⟨rfl, rfl, fun _ _ => rfl, fun impossible => by cases impossible⟩
  · refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> intros <;> rfl
  · intro m before
    rcases m with _ | (_ | (_ | (_ | m))) <;> first | exact ⟨rfl, rfl⟩ | omega
  · intro m before
    rcases m with _ | (_ | (_ | m)) <;> first | exact ⟨rfl, rfl, rfl⟩ | omega
  · refine ⟨⟨selectedRow, ?_, by intro impossible; cases impossible⟩, ⟨2, by decide, (observed c).revision, ?_, ?_⟩,
      noDelivery c false⟩ <;> cases c <;> first | rfl | simp [WrongCreditCase.wrongRevision, observed, probe]
  · refine ⟨⟨selectedRow, ?_, by intro impossible; cases impossible⟩, ⟨2, by decide, (observed c).revision, ?_, ?_⟩,
      noDelivery c true⟩ <;> cases c <;> first | rfl | simp [WrongCreditCase.wrongRevision, observed, probe]
  · rintro ⟨⟨x, found, credited⟩, _⟩
    let actual := (world (owedState c false)).dispatch.issues 0 |>.getD selectedRow
    have stored : (world (good.state 4)).dispatch.issues 0 = some actual := by cases c <;> rfl
    change (world (good.state 4)).dispatch.issues 0 = some x at found
    have same := Option.some.inj (stored.symm.trans found)
    subst x
    cases c <;> cases credited
  · exact wrongCreditBreaksOpaqueTrain (probe := probe) (prior := selectedRow) (by cases c <;> rfl)
      (by intro impossible; cases impossible) counted (noDelivery c true)

theorem rejectedCreditControl : r12_05_falseDelivery { fleet := .creditsRejectedDelivery } :=
  wrongCreditControl .rejected

theorem outsideCreditControl : r12_05_wrongBase { fleet := .creditsOutsideDelivery } :=
  wrongCreditControl .outside

theorem olderCreditControl : r12_05_wrongRevision { fleet := .creditsOldDelivery } :=
  wrongCreditControl .revision

#print axioms rejectedCreditControl
#print axioms outsideCreditControl
#print axioms olderCreditControl

end Engine.V7.Contracts.Proofs.R12a
