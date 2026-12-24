import Engine.Contracts
import Engine.NativeDrainControls

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def rootKey : EscalationKey := ⟨0, 0⟩
private def root : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def ticket : StartClock := ⟨rootKey, .architect, 1⟩
private def pendingAttempt : Attempt := ⟨rootKey, .architect, .pending⟩
private def subject : CheckSubject := ⟨0, 2⟩
private def revised : CloseBasis := { root.closeBasis with issueRevision := 2 }
private def withWorld (f : TimedFleet.State) (w : World) : TimedFleet.State :=
  { f with fleet := { f.fleet with engine := { f.fleet.engine with world := w } } }

private def buffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := RuleRunner.grantLaunchState merge 6
  { s with native := s.native.ingest s.fleet.now (.ready 3) }

private def receive (s : RuleRunner.State) : World :=
  let w := s.fleet.fleet.engine.world
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 3 (some { pendingAttempt with phase := .running })
    architectAuthority := put w.daemon.architectAuthority rootKey (some 3) } }

private def connected (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := buffered merge
  let f := NativeTiming.acceptReady s.fleet 3 ticket (receive s)
  { s with fleet := f, native := { s.native.captureFleet s.fleet (.connected 3) f with pendingInput := none } }

private theorem attachedNone {s : RuleRunner.State} (unattached : s.modeIssue = none) (f : TimedFleet.State) :
    s.keepsMode f := by
  intro i bound
  rw [unattached] at bound
  cases bound

private theorem firstTurn (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (buffered merge) .daemon (.acceptReady 3) (connected merge) := by
  let s := buffered merge
  let f := (connected merge).fleet
  have native : Original.permitsDrainFleet s (.connected 3) f := by
    refine ⟨fun i row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect noQueue
      cases kind <;> cases noQueue
    · rintro i ⟨kind, id⟩ didWrite
      cases kind <;> try cases didWrite
      by_cases exactId : id = 3
      · subst id
        by_cases exactIssue : i = 0
        · subst i
          refine ⟨?_, fun impossible => by cases impossible⟩
          intro stamp found
          have typed : (⟨3, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = stamp := Option.some.inj found
          subst stamp
          exact ⟨root, rfl, Or.inl ⟨(by intro no; cases no), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
        · have owner := (Bool.and_eq_true_iff.mp didWrite).1
          change decide (0 = i) = true at owner
          exact (exactIssue (of_decide_eq_true owner).symm).elim
      · simp [NativeDrain.captureCommit, Ne.symm exactId] at didWrite
  exact .acceptReady s 3 ticket (receive s) rfl ⟨rfl, rfl, rfl⟩ rfl
    ⟨Or.inl ⟨root, rfl, rfl, Or.inl rfl⟩, Or.inr (RuleRunner.Rules.permitsEpochZero _ _ _ rfl)⟩
    (by change 0 < 1; decide)
    (.receiveRunning _ 3 pendingAttempt root rfl rfl rfl rfl rfl) (attachedNone rfl f) native

private abbrev basisEvent : TimedFleet.Event := .base (.engine (.engine (.basisRecorded 0)))
private abbrev endEvent : TimedFleet.Event := .exitedWithoutAct 3

private def correctedBasis (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := connected merge
  let w := s.fleet.fleet.engine.world
  let recorded := { w with dispatch := { w.dispatch with
    issues := put w.dispatch.issues 0 (some { root with closeBasis := revised }) } }
  let f := withWorld s.fleet recorded
  { s with fleet := f, native := s.native.captureFleet s.fleet basisEvent f }

private theorem basisStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (connected merge) .dispatch (.fleet basisEvent) (correctedBasis merge) := by
  let s := connected merge
  let f := (correctedBasis merge).fleet
  have move : TimedFleet.Step s.fleet .dispatch basisEvent f :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.recordBasis _ 0 root revised rfl rfl) rfl)
      trivial trivial) trivial trivial
  have native : Original.permitsNativeFleet s basisEvent f := by
    refine ⟨trivial, ?_⟩
    intro before after old new
    have same := Option.some.inj (old.symm.trans (show (world s).dispatch.issues 0 = some root from rfl))
    have updated := Option.some.inj (new.symm.trans (show (NativeDuties.world f).dispatch.issues 0 =
      some { root with closeBasis := revised } from rfl))
    subst before
    subst after
    exact ⟨rfl, rfl⟩
  have gate : Original.permitsDrainFleet s basisEvent f := by
    refine ⟨?_, ?_, ?_⟩
    · intro i row found
      by_cases same : i = 0
      · subst i
        have eq := Option.some.inj found
        subst row
        exact ⟨{ root with closeBasis := revised }, rfl, rfl, rfl⟩
      · change put (put (fun _ => none) 0 (some ({ row := ⟨.todo, true, ⟨1, 0⟩⟩ } : Issue)))
          0 (some root) i = some row at found
        simp [put, same] at found
    · rintro i ⟨kind, id⟩ row impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native move) (RuleRunner.State.keepsModeAtOfKeepsMode (attachedNone rfl f))
    rfl trivial (Or.inl rfl) native gate

private def withDebt (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := correctedBasis merge
  let f := NativeDuties.recordCheck s.fleet rootKey { root with closeBasis := revised } subject (some .holds) 4
  { s with fleet := f, native := { s.native with
      duties := s.native.duties.markSource (.check subject) rootKey 4 } }

private theorem debtStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (correctedBasis merge) .dispatch (.duties (.check rootKey subject (some .holds) 4))
      (withDebt merge) :=
  .duties _ trivial (.check _ _ _ rootKey subject (some .holds) 4 { root with closeBasis := revised }
    rfl rfl rfl (by intro h; cases h) ⟨rfl, rfl⟩) (attachedNone rfl _)

private abbrev exitEvent : TimedFleet.Event := .processExit 3 .ended

/-- The runtime reports that attempt 3's process ended (R50's real exit). -/
private def exited (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := withDebt merge
  let f := { s.fleet with exits := put s.fleet.exits 3 (some .ended) }
  { s with fleet := f, native := s.native.captureFleet s.fleet exitEvent f }

private theorem exitStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (withDebt merge) .daemon (.fleet exitEvent) (exited merge) := by
  let s := withDebt merge
  let f := (exited merge).fleet
  have move : TimedFleet.Step s.fleet .daemon exitEvent f :=
    .processExit _ 3 .ended ⟨rootKey, .architect, .running⟩ rfl rfl rfl
  have gate : Original.permitsDrainFleet s exitEvent f := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ row impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native move) (RuleRunner.State.keepsModeAtOfKeepsMode (attachedNone rfl f))
    rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ gate

private def departed (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := exited merge
  let f := { s.fleet with fleet := s.fleet.afterFailure 3 ⟨rootKey, .architect, s.fleet.now⟩ .endedWithoutAct }
  { s with fleet := f, native := s.native.captureFleet s.fleet endEvent f }

/-- Attempt 3 recorded no act: no decision, report, wait, parent choice,
final request or refusal decision names it, and the run has no person wait. -/
private theorem idle (merge : OpaqueMerge.State) : ¬ (exited merge).fleet.actedBy 3 rootKey := by
  rintro (⟨_, _, found, _⟩ | ⟨_, _, found, _⟩ | ⟨_, _, found, _⟩ | ⟨_, _, found, _⟩ |
    ⟨_, _, found, _⟩ | ⟨_, _, found, _⟩ | ⟨_, _, found, _⟩) <;> cases found

private theorem departStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (exited merge) .daemon (.fleet endEvent) (departed merge) := by
  let s := exited merge
  let f := (departed merge).fleet
  have move : TimedFleet.Step s.fleet .daemon endEvent f :=
    .exitedWithoutAct _ 3 rootKey rfl ⟨_, rfl, rfl, Or.inl rfl⟩ (idle merge) rfl
  have gate : Original.permitsDrainFleet s endEvent f := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ row impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native move) (RuleRunner.State.keepsModeAtOfKeepsMode (attachedNone rfl f))
    rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ gate

/-- The ordinary check duty is created for the live architect of a root. The
runtime then reports that its process ended with no act, which records an
unproductive failure (R50) and leaves that exact open duty and its original
clock in place, without a delivery receipt. This is the prefix for the
all-fail control. -/
theorem bootToUndeliveredDutyDeparture (merge : OpaqueMerge.State) :
    ∃ live gone : RuleRunner.State, ∃ key : EscalationKey,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) live ∧
      (world live).currentArchitect key 3 ∧ DutyOpen live key (.work 4) ∧
      RuleRunner.Step Original live .daemon (.fleet endEvent) gone ∧
      (world gone).daemon.attempts 3 = some ⟨key, .architect, .ended⟩ ∧
      DutyOpen gone key (.work 4) ∧ DutyClock gone (.work 4) = DutyClock live (.work 4) ∧
      gone.native.duties.reads (.work 4, 3) = none := by
  let s := RuleRunner.grantLaunchState merge 6
  have launched : RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) s :=
    .next (.next (.next (.next (.next (.next .initial (RuleRunner.grantLaunchStep merge 0 (by decide)))
      (RuleRunner.grantLaunchStep merge 1 (by decide))) (RuleRunner.grantLaunchStep merge 2 (by decide)))
      (RuleRunner.grantLaunchStep merge 3 (by decide))) (RuleRunner.grantLaunchStep merge 4 (by decide)))
      (RuleRunner.grantLaunchStep merge 5 (by decide))
  have ready : RuleRunner.Step Original s .daemon (.ingress (.ready 3)) (buffered merge) := .ingress s _ rfl
  exact ⟨exited merge, departed merge, rootKey,
    .next (.next (.next (.next (.next launched ready) (firstTurn merge)) (basisStep merge)) (debtStep merge))
      (exitStep merge),
    ⟨rfl, rfl⟩, ⟨_, rfl, rfl, rfl⟩, departStep merge, rfl, ⟨_, rfl, rfl, rfl⟩, rfl, rfl⟩

def dutyDepartureState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  match n with
  | 7 => buffered merge
  | 8 => connected merge
  | 9 => correctedBasis merge
  | 10 => withDebt merge
  | 11 => exited merge
  | _ => if n < 7 then RuleRunner.grantLaunchState merge n else departed merge

def dutyDepartureEvent (n : Nat) : RuleRunner.Event :=
  match n with
  | 6 => .ingress (.ready 3)
  | 7 => .acceptReady 3
  | 8 => .fleet basisEvent
  | 9 => .duties (.check rootKey subject (some .holds) 4)
  | 10 => .fleet exitEvent
  | 11 => .fleet endEvent
  | _ => RuleRunner.grantLaunchEvent n

def dutyDepartureOwner (n : Nat) : Part :=
  match n with
  | 8 | 9 => .dispatch
  | 10 | 11 => .daemon
  | _ => RuleRunner.grantLaunchOwner n

theorem dutyDeparturePrefixEdge (merge : OpaqueMerge.State) (n : Nat) (within : n < 12) :
    ComposedStep Original (dutyDepartureState merge n) {} (dutyDepartureOwner n)
      (dutyDepartureEvent n) none (dutyDepartureState merge (n + 1)) {} := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  · exact ⟨RuleRunner.grantLaunchStep merge 0 (by decide), rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨RuleRunner.grantLaunchStep merge 1 (by decide), rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨RuleRunner.grantLaunchStep merge 2 (by decide), rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨RuleRunner.grantLaunchStep merge 3 (by decide), rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨RuleRunner.grantLaunchStep merge 4 (by decide), rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨RuleRunner.grantLaunchStep merge 5 (by decide), rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨.ingress _ _ rfl, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨firstTurn merge, rfl, Or.inr (Or.inr ⟨.ready 3, rfl, Or.inl rfl⟩)⟩
  · exact ⟨basisStep merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨debtStep merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨exitStep merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨departStep merge, rfl, Or.inr (Or.inl trivial)⟩
  · omega

#print axioms dutyDepartureState
#print axioms dutyDepartureEvent
#print axioms dutyDepartureOwner
#print axioms dutyDeparturePrefixEdge

#print axioms bootToUndeliveredDutyDeparture

end Engine.V7.Contracts.Proofs.R9
