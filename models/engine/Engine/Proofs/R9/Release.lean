import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private theorem recordReleaseEndKeeps {s : RuleRunner.NativeState} {phase : Fleet.Release}
    {event wanted : Nat} (known : s.releaseEnds wanted = some ()) :
    (s.recordReleaseEnd phase event).releaseEnds wanted = some () := by
  unfold RuleRunner.NativeState.recordReleaseEnd
  split
  · by_cases same : wanted = event
    · simp [put, same]
    · simp [put, same, known]
  · exact known

private theorem gapKeepsReleaseEnds (s : RuleRunner.NativeState) (a b : TimedFleet.State)
    (e : GapControls.Event) : (s.captureGap a e b).releaseEnds = s.releaseEnds := by
  unfold RuleRunner.NativeState.captureGap
  cases s.limits <;> cases e <;> rfl

private theorem ingressKeepsReleaseEnds (s : RuleRunner.NativeState) (now : Nat) (e : RuleRunner.Ingress) :
    (s.ingest now e).releaseEnds = s.releaseEnds := by
  cases e <;> rfl

private theorem stepKeepsReleaseEnd {rules : Rules} {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step rules s p e t) (episode : Nat) (known : s.native.releaseEnds episode = some ()) :
    t.native.releaseEnds episode = some () := by
  cases move <;> first
  | exact known
  | rw [ingressKeepsReleaseEnds]; exact known
  | exact recordReleaseEndKeeps known
  | rw [gapKeepsReleaseEnds]; exact known

private theorem releaseEndFrame {rules : Rules} {s t : RuleRunner.State} {p episode}
    (move : RuleRunner.Step rules s p (.releaseEndInput episode) t) :
    t.fleet = s.fleet ∧ t.native.releaseEnds =
      if s.fleet.fleet.release = .active episode then put s.native.releaseEnds episode (some ())
      else s.native.releaseEnds := by
  cases move
  refine ⟨rfl, ?_⟩
  unfold RuleRunner.NativeState.recordReleaseEnd
  split <;> rfl

/-- Raw completion records the exact active episode without opening its start gate. -/
theorem releaseEndRecordsWhilePaused (r : Runner Original) (n episode : Nat)
    (active : (fleet (r.state n)).release = .active episode)
    (label : r.event n = .releaseEndInput episode) :
    (fleet (r.state (n + 1))).release = .active episode ∧
      (r.state (n + 1)).native.releaseEnds episode = some () := by
  obtain ⟨same, marked⟩ := releaseEndFrame (r.nativeStepAt n _ label (by intro a bad; cases bad))
  exact ⟨(congrArg (fun f : TimedFleet.State => f.fleet.release) same).trans active,
    by rw [marked, ite_eq_left active]; simp [put]⟩

/-- The receipt is durable across any following schedule, including reboot. -/
theorem recordedReleaseEndPersists (r : Runner Original) (n episode : Nat)
    (known : (r.state n).native.releaseEnds episode = some ()) :
    ∀ m ≥ n, (r.state m).native.releaseEnds episode = some () := by
  have preserved (k : Nat) : (r.state (n + k)).native.releaseEnds episode = some () := by
    induction k with
    | zero => exact known
    | succ k ih =>
      have valid := r.valid (n + k)
      cases label : r.senderEvent (n + k) with
      | none =>
        rw [label] at valid
        exact stepKeepsReleaseEnd valid.1 episode ih
      | some action =>
        have unchanged := ((r.senderMoveAt (n + k) action).mp label).2.1
        exact (congrArg (fun s : RuleRunner.State => s.native.releaseEnds episode) unchanged).trans ih
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  exact preserved k

private theorem finishDrainsNoModeEffects (s : RuleRunner.State) (t : TimedFleet.State)
    (episode : Nat) (same : t.fleet.engine.world.dispatch.issues = s.fleet.fleet.engine.world.dispatch.issues) :
    Original.permitsDrainFleet s (.finishRelease episode) t := by
  unfold RuleRunner.Rules.permitsDrainFleet
  split
  · trivial
  · refine ⟨?_, ?_, ?_⟩
    · intro i x found
      exact ⟨x, (congrFun same i).trans found, rfl, rfl⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> contradiction
    · rintro i ⟨kind, id⟩ captured
      cases kind <;> contradiction

/-- The daemon can reopen only the exact recorded episode. This step is
independent of another operator input, including after replay. -/
theorem recordedReleaseEndEnablesFinish (s : RuleRunner.State) (episode : Nat)
    (active : s.fleet.fleet.release = .active episode)
    (recorded : s.native.releaseEnds episode = some ())
    (actor : ∃ owner, s.fleet.releaseActor = some owner)
    (empty : s.native.pendingInput = none)
    (online : ∀ cursor, s.gap = some cursor → cursor.connected = true)
    (mode : s.keepsMode s.fleet) :
    ∃ e t, timedEvent e = some (.finishRelease episode) ∧ RuleRunner.Step Original s .daemon e t ∧
      RuleRunner.NativeUrgency.permits Original s e ∧ t.fleet.fleet.release = .ready episode := by
  obtain ⟨owner, ownerRecorded⟩ := actor
  let f : Fleet.State := { s.fleet.fleet with release := .ready episode }
  let t : TimedFleet.State := { s.fleet with fleet := f, releaseActor := none }
  have actual : TimedFleet.Step s.fleet .daemon (.finishRelease episode) t :=
    .finishRelease _ episode owner f ownerRecorded (.releaseFinished _ _ active)
  have modeAfter : s.keepsMode t := mode
  have normal : Original.allowsNormal s.native := by simp [RuleRunner.Rules.allowsNormal, empty]
  have native : Original.permitsNativeFleet s (.finishRelease episode) t := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · exact ⟨normal, recorded⟩
  have drain := finishDrainsNoModeEffects s t episode rfl
  cases tracking : s.gap with
  | none =>
    exact ⟨.fleet _, _, rfl, .fleet s (.native actual) modeAfter tracking trivial (Or.inl rfl) native drain,
      Or.inr (Or.inl normal), rfl⟩
  | some cursor =>
    have routed : GapControls.Step .original (cursor.withFleet s.fleet) .daemon
        (.fleet (.finishRelease episode)) ((cursor.withFleet s.fleet).afterFleet .daemon t) :=
      .native _ actual (Or.inr (online cursor tracking)) (Or.inl trivial)
    have nativeGap : Original.permitsNativeGap s (.fleet (.finishRelease episode)) t := by
      unfold RuleRunner.Rules.permitsNativeGap
      split
      · trivial
      · exact native
    have drainGap : Original.permitsDrainGap s (.fleet (.finishRelease episode)) t := by
      unfold RuleRunner.Rules.permitsDrainGap
      split
      · trivial
      · exact drain
    exact ⟨.gap (.fleet _), _, rfl,
      .gap s tracking routed modeAfter (Or.inl rfl) nativeGap drainGap, Or.inr (Or.inl normal), rfl⟩


theorem releaseIntakeWitness (merge : OpaqueMerge.State) :
    ∃ empty active recorded ready : RuleRunner.State,
      empty.fleet = { fleet := { engine := { world := {} } } } ∧
      RuleRunner.Step Original empty .daemon (.fleet (.beginRelease 1)) active ∧
      RuleRunner.Step Original active .daemon (.releaseEndInput 1) recorded ∧
      recorded.fleet.fleet.release = .active 1 ∧ recorded.native.releaseEnds 1 = some () ∧
      RuleRunner.Step Original recorded .daemon (.fleet (.finishRelease 1)) ready ∧
      ready.fleet.fleet.release = .ready 1 := by
  let empty : RuleRunner.State := {
    fleet := { fleet := { engine := { world := {} } } }
    merge
    mode := OpaqueModeDrain.initial .a2
    native := { limits := some {} } }
  let pausedFleet := { empty.fleet with
    fleet := { empty.fleet.fleet with release := .active 1 }
    releaseActor := some (.operator 0) }
  let active := { empty with
    fleet := pausedFleet
    native := empty.native.captureFleet empty.fleet (.beginRelease 1) pausedFleet }
  let recorded := { active with native := active.native.recordReleaseEnd (.active 1) 1 }
  let readyFleet := { recorded.fleet with
    fleet := { recorded.fleet.fleet with release := .ready 1 }
    releaseActor := none }
  let ready := { recorded with
    fleet := readyFleet
    native := recorded.native.captureFleet recorded.fleet (.finishRelease 1) readyFleet }
  have begin : TimedFleet.Step empty.fleet .daemon (.beginRelease 1) pausedFleet :=
    .beginRelease _ _ _ _ (Or.inr (Or.inl rfl)) (.releaseBegan _ 0 1 rfl (by decide))
  have beginDrain : Original.permitsDrainFleet empty (.beginRelease 1) pausedFleet := by
    refine ⟨?_, ?_, ?_⟩
    · intro _ _ impossible
      cases impossible
    · rintro _ ⟨kind, id⟩ effect impossible
      cases kind <;> contradiction
    · rintro _ ⟨kind, id⟩ impossible
      cases kind <;> contradiction
  have finish : TimedFleet.Step recorded.fleet .daemon (.finishRelease 1) readyFleet :=
    .finishRelease _ _ (.operator 0) _ rfl (.releaseFinished _ 1 rfl)
  refine ⟨empty, active, recorded, ready, rfl, ?_, .releaseEndInput active 1, rfl, rfl, ?_, rfl⟩
  · exact .fleet empty (.native begin) (by simp [empty, RuleRunner.State.keepsMode])
      rfl trivial (Or.inl rfl) ⟨trivial, Or.inl ⟨rfl, Or.inl (by decide)⟩⟩ beginDrain
  · exact .fleet recorded (.native finish) (by simp [empty, active, recorded, RuleRunner.State.keepsMode])
      rfl trivial (Or.inl rfl) ⟨trivial, rfl⟩ (finishDrainsNoModeEffects recorded readyFleet 1 rfl)

#print axioms releaseIntakeWitness
#print axioms recordedReleaseEndEnablesFinish
#print axioms releaseEndRecordsWhilePaused
#print axioms recordedReleaseEndPersists

end Engine.V7.Contracts.Proofs.R9
