import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def personKey : EscalationKey := ⟨0, 0⟩
private def personIssue : Issue := { row := ⟨.in_progress, true, ⟨0, 0⟩⟩ }
private def ask : PersonAsk := ⟨personKey, 4, .workDecision 7⟩
private def slot : Admission.Reservation := ⟨0, personKey, personIssue.row.basis, .alreadyWorking⟩

private def readerStartDrain : NativeDrain.State :=
  ({} : NativeDrain.State).setRows 0 { effects := put (fun _ => none) (.start, 8) (some ⟨8, .start, .a2, 0⟩) }

private def waitingFixture (merge : OpaqueMerge.State) : RuleRunner.State := {
  fleet := { fleet := {
    occupied := [slot]
    engine := { capacity := 1, world := {
      dispatch := {
        issues := put (fun _ => none) 0 (some personIssue)
        personAsks := put (fun _ => none) 3 (some ask) }
      agents := { personAskIntents := put (fun _ => none) 3 (some ask) }
      daemon := {
        slots := [0]
        attempts := put (fun _ => none) 8 (some ⟨personKey, .architect, .running⟩)
        architectAuthority := put (fun _ => none) personKey (some 8) } } } } }
  merge
  mode := OpaqueModeDrain.initial .a2
  native := { limits := some {}, drain := readerStartDrain } }

private def nextFleet (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private def worldWith (s : TimedFleet.State) (w : World) : TimedFleet.State :=
  { s with fleet := { s.fleet with engine := { s.fleet.engine with world := w } } }

private abbrev core (e : Engine.V6.Event) : TimedFleet.Event := .base (.engine (.engine e))
private abbrev declare := core (.declarePersonWait 0 3 8)
private abbrev accept := core (.acceptPersonWait 0)
private abbrev depart := core (.attemptEnded 8)
private abbrev wake := core (.wakePersonWait 0)
private abbrev propose := core (.rankProposed 1)
private abbrev publish := core (.rankCommitted 1)

private inductive WaitEdge : TimedFleet.Event → Prop where
  | declareWait : WaitEdge declare
  | acceptWait : WaitEdge accept
  | departWait : WaitEdge depart
  | wakeWait : WaitEdge wake
  | proposeRank : WaitEdge propose
  | publishRank : WaitEdge publish

private theorem liftWaitEdge {s : RuleRunner.State} {p e} {f : TimedFleet.State}
    (move : TimedFleet.Step s.fleet p e f) (kind : WaitEdge e)
    (free : s.gap = none) (unbuffered : s.native.pendingInput = none) (unattached : s.modeIssue = none)
    (native : Original.permitsNativeFleet s e f)
    (sameIssue : (NativeDrain.world f).dispatch.issues = (world s).dispatch.issues) :
    ComposedStep Original s {} p (.fleet e) none (nextFleet s e f) {} := by
  have keep : s.keepsMode f := by
    intro i tracked
    rw [unattached] at tracked
    cases tracked
  have drain : Original.permitsDrainFleet s e f := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun i x found => ⟨x, (congrFun sameIssue i).trans found, rfl, rfl⟩, ?_, ?_⟩
      · rintro i ⟨tag, id⟩ effect captured
        cases kind <;> cases tag <;> cases captured
      · rintro i ⟨tag, id⟩ written
        cases kind <;> cases tag <;> cases written
  exact ⟨.fleet s (.native move) (RuleRunner.State.keepsModeAtOfKeepsMode keep)
    free (by cases kind <;> trivial) (Or.inl rfl) native drain, rfl,
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, unbuffered]))⟩

private theorem coreMove {f : TimedFleet.State} {p e w}
    (move : Move (NativeDuties.world f) p e w) (current : V7.Event.currentV7 e = true)
    (allowed : Fleet.allowCore (.engine e)) (gate : f.fleet.engineGate (.engine e))
    (regular : TimedFleet.regular (.engine (.engine e))) (sample : f.baseGuard (.engine (.engine e))) :
    TimedFleet.Step f p (core e) (worldWith f w) := by
  cases e <;>
    exact .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ move current) allowed gate) regular sample

/-- The configured composed runner accepts the architect's exact wait, keeps
its slot after the architect ends, atomically records the person's response
and its duty, and wakes precisely the answered registration. -/
theorem permittedPersonWaitWitness (merge : OpaqueMerge.State) :
    ∃ s d w alone answer awake : RuleRunner.State,
      ComposedStep Original s {} .agent (.fleet declare) none d {} ∧
      ComposedStep Original d {} .daemon (.fleet accept) none w {} ∧
      CurrentWait w personKey 3 ∧ (fleet w).hasAdmittedSlot personKey ∧
      (world w).dispatch.personAnswers 3 = none ∧
      ComposedStep Original w {} .daemon (.fleet depart) none alone {} ∧
      (∀ id, ¬ (world alone).currentArchitect personKey id) ∧
      ComposedStep Original alone {} .dispatch (.duties (.answer 3 7)) none answer {} ∧
      (world answer).dispatch.personAnswers 3 = some () ∧ DutyOpen answer personKey (.work 7) ∧
      ComposedStep Original answer {} .daemon (.fleet wake) none awake {} ∧
      (world awake).daemon.personWaits 0 = none ∧ (fleet awake).hasAdmittedSlot personKey ∧
      ArchitectOwed awake personKey := by
  let s := waitingFixture merge
  let dWorld := { world s with agents := { (world s).agents with
    personWaitIntents := put (world s).agents.personWaitIntents 0 (some 3) } }
  let d := nextFleet s declare (worldWith s.fleet dWorld)
  let wWorld := { world d with daemon := { (world d).daemon with
    personWaits := put (world d).daemon.personWaits 0 (some 3) } }
  let w := nextFleet d accept (worldWith d.fleet wWorld)
  let loneWorld := { world w with daemon := { (world w).daemon with
    attempts := put (world w).daemon.attempts 8 (some ⟨personKey, .architect, .ended⟩) } }
  let alone := nextFleet w depart (worldWith w.fleet loneWorld)
  let answerFleet := NativeDuties.recordAnswer alone.fleet 3 7 ask
  let answeredDuties := alone.native.duties.markSource (.answer 3) personKey 7
  let answer := { alone with fleet := answerFleet, native := { alone.native with
    duties := answeredDuties, choice := alone.native.captureChoice alone.fleet answerFleet } }
  let awakeWorld := { world answer with daemon := { (world answer).daemon with
    personWaits := put (world answer).daemon.personWaits 0 none } }
  let awake := nextFleet answer wake (worldWith answer.fleet awakeWorld)
  have declared : TimedFleet.Step s.fleet .agent declare d.fleet :=
    coreMove (.declarePersonWait (world s) 3 0 8 ask personIssue rfl rfl rfl rfl ⟨rfl, rfl⟩ (List.mem_cons_self ..))
      rfl trivial trivial trivial trivial
  have accepted : TimedFleet.Step d.fleet .daemon accept w.fleet :=
    coreMove (.acceptPersonWait (world d) 0 3 rfl rfl) rfl trivial trivial trivial trivial
  have leaving : TimedFleet.Step w.fleet .daemon depart alone.fleet :=
    coreMove (.endAttempt (world w) 8 ⟨personKey, .architect, .running⟩ rfl (by decide))
      rfl trivial trivial trivial ⟨_, rfl, rfl⟩
  have answered : RuleRunner.Step Original alone .dispatch (.duties (.answer 3 7)) answer := by
    refine .duties alone trivial (.answer _ _ _ 3 7 ask rfl rfl ?_) (by intro _ h; cases h)
    exact ⟨rfl, rfl⟩
  have woke : TimedFleet.Step answer.fleet .daemon wake awake.fleet :=
    coreMove (.wakePersonWait (world answer) 0 3 rfl rfl) rfl trivial trivial trivial
      ⟨3, ask, personIssue, rfl, rfl, rfl, rfl, rfl, Or.inl rfl⟩
  have held : (fleet awake).hasAdmittedSlot personKey := ⟨slot, List.mem_cons_self .., rfl, Or.inl rfl⟩
  have noLive : ¬ LiveOrReplacing (world awake) personKey := by
    rintro ⟨id, attempt, current, _, _, phase⟩
    by_cases same : id = 8
    · subst id
      have eq : (⟨personKey, .architect, .ended⟩ : Attempt) = attempt := Option.some.inj current
      subst attempt
      rcases phase with h | h <;> cases h
    · change put (put (fun _ => none) 8 (some ⟨personKey, .architect, .running⟩)) 8
        (some ⟨personKey, .architect, .ended⟩) id = some attempt at current
      simp [put, same] at current
  refine ⟨s, d, w, alone, answer, awake, ?_, ?_, ?_, held, rfl, ?_, ?_, ?_, rfl, ?_, ?_, rfl, held, ?_⟩
  · exact liftWaitEdge declared .declareWait rfl rfl rfl ⟨trivial, ask, rfl, rfl, ⟨personIssue, rfl, rfl, Or.inl rfl⟩,
      held, ⟨rfl, rfl⟩, Or.inl ⟨⟨personIssue, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩ rfl
  · exact liftWaitEdge accepted .acceptWait rfl rfl rfl ⟨trivial, 3, ask, rfl, rfl, rfl, rfl,
      ⟨personIssue, rfl, rfl, Or.inl rfl⟩, held⟩ rfl
  · exact ⟨ask, rfl, rfl, rfl, rfl, rfl, ⟨personIssue, rfl, rfl, Or.inl rfl⟩⟩
  · exact liftWaitEdge leaving .departWait rfl rfl rfl ⟨trivial, trivial⟩ rfl
  · intro id live
    exact noLive ⟨id, _, live.2, rfl, rfl, Or.inl rfl⟩
  · exact ⟨answered, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨_, rfl, rfl, rfl⟩
  · exact liftWaitEdge woke .wakeWait rfl rfl rfl
      ⟨trivial, 3, ask, rfl, rfl, rfl, rfl, held, Or.inl ⟨personIssue, rfl, rfl, rfl, rfl, rfl⟩⟩ rfl
  · refine ⟨⟨personIssue, slot, List.mem_cons_self .., rfl, rfl, rfl, Or.inl rfl, ?_, Or.inl rfl⟩, noLive,
      personIssue, rfl, rfl, rfl, rfl, rfl⟩
    rintro ⟨_, _, impossible, _⟩
    cases impossible

/-- Ranking a capacity contender is a controller act, not an act on the
holder's reservation. Dispatch applies the proposed rank without moving
the sole held slot. -/
theorem controllerRanksAtCapacityWitness (merge : OpaqueMerge.State) :
    ∃ s proposed published,
      (fleet s).engine.capacity = 1 ∧ (world s).daemon.slots = [0] ∧
      ComposedStep Original s {} .controller (.fleet propose) none proposed {} ∧
      (world proposed).controller.proposedRank 1 = some 0 ∧
      ComposedStep Original proposed {} .dispatch (.fleet publish) none published {} ∧
      (world published).dispatch.rank 1 = some 0 ∧ (world published).daemon.slots = [0] ∧
      (fleet published).occupied = (fleet s).occupied := by
  let base := waitingFixture merge
  let child : Issue := { row := ⟨.todo, true, ⟨0, 0⟩⟩ }
  let s := { base with fleet := worldWith base.fleet { world base with dispatch := { (world base).dispatch with
    issues := put (world base).dispatch.issues 1 (some child) } } }
  let proposal := { world s with controller := { (world s).controller with
    proposedRank := put (world s).controller.proposedRank 1 (some 0) } }
  let writing := nextFleet s propose (worldWith s.fleet proposal)
  let rank := { world writing with dispatch := { (world writing).dispatch with
    rank := put (world writing).dispatch.rank 1 (some 0) } }
  let written := nextFleet writing publish (worldWith writing.fleet rank)
  have authored : TimedFleet.Step s.fleet .controller propose writing.fleet :=
    coreMove (.proposeRank (world s) 1 0) rfl trivial trivial trivial trivial
  have committed : TimedFleet.Step writing.fleet .dispatch publish written.fleet :=
    coreMove (.commitRank (world writing) 1 0 rfl) rfl trivial trivial trivial trivial
  exact ⟨s, writing, written, rfl, rfl,
    liftWaitEdge authored .proposeRank rfl rfl rfl ⟨trivial, trivial⟩ rfl,
    rfl, liftWaitEdge committed .publishRank rfl rfl rfl ⟨trivial, trivial⟩ rfl, rfl, rfl, rfl⟩

#print axioms controllerRanksAtCapacityWitness
#print axioms permittedPersonWaitWitness

end Engine.V7.Contracts.Proofs.R9
