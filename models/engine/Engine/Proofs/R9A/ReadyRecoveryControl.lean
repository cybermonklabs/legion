import Engine.RuleRunner

namespace Engine.V7.RuleRunner.ReadyRecoveryControl

open Engine.V6 TimedFleet

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨0, 0⟩⟩ }
private def ticket : StartClock := ⟨key, .architect, 5⟩
private def frame : OpaqueModeDrain.Effect := ⟨8, .executionGrant, .a2, 0⟩
private def sent (merge : OpaqueMerge.State) : State := {
  merge
  mode := OpaqueModeDrain.initial .a2
  native := { limits := some {}, drain := { rows := fun i => if i = 0 then
    { effects := put (fun _ => none) (.executionGrant, 8) (some frame) }
    else {} } }
  fleet := {
    now := 4
    starts := put (fun _ => none) 8 (some ticket)
    sent := put (fun _ => none) 8 (some ())
    fleet := { engine := { world := {
      dispatch := { issues := put (fun _ => none) 0 (some row) }
      daemon := {
        slots := [0]
        attempts := put (fun _ => none) 8 (some ⟨key, .architect, .pending⟩)
        runtimeOutbox := put (fun _ => none) 8 (some key) } } } } } }

private def crashed (merge : OpaqueMerge.State) : State :=
  let s := sent merge
  { s with native := { s.native with drain := s.native.drain.setControl 0 { process := .crashed } } }

private def buffered (merge : OpaqueMerge.State) : State :=
  let s := crashed merge
  { s with native := s.native.ingest s.fleet.now (.ready 8) }

private theorem crashAndIntake (merge : OpaqueMerge.State) :
    Step {} (sent merge) .dispatch (.drain (.crash 0)) (crashed merge) ∧
    Step {} (crashed merge) .daemon (.ingress (.ready 8)) (buffered merge) := by
  exact ⟨.drain _ rfl (.crash _ _ 0 (show OpaqueModeDrain.Process.running ≠ .crashed by decide))
    (by simp [sent, State.keepsMode]) (Or.inr (Or.inr (by simp [sent]))), .ingress _ _⟩

private def stored : SavedReady := ⟨ticket, frame, 4⟩

private theorem validBuffered (merge : OpaqueMerge.State) : (buffered merge).validReady 8 stored :=
  ⟨⟨rfl, rfl, rfl⟩, rfl, rfl, by decide, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
    row, rfl, rfl, Or.inl rfl, rfl, rfl, rfl⟩

private theorem deferBuffered (merge : OpaqueMerge.State) :
    ({} : Rules).deferReady (buffered merge) 8 stored :=
  ⟨rfl, rfl, rfl, rfl, validBuffered merge, rfl⟩

private def retained (merge : OpaqueMerge.State) : State :=
  let s := buffered merge
  { s with native := { s.native with
    pendingInput := none
    savedReady := put s.native.savedReady 8 (some stored) } }

private def discarded (merge : OpaqueMerge.State) : State :=
  let s := buffered merge
  { s with native := { s.native with pendingInput := none } }

private theorem tick {rules : Rules} (s : State)
    (loose : s.gap = none) (unattached : s.modeIssue = none) (normal : rules.allowsNormal s.native) :
    let f := { s.fleet with now := s.fleet.now + 1 }
    Step rules s .daemon (.fleet .tick) { s with fleet := f, native := s.native.captureFleet s.fleet .tick f } := by
  intro f
  apply Step.fleet s (.native (.tick s.fleet)) (by simp [State.keepsMode, unattached]) loose trivial (Or.inl rfl)
  · unfold Rules.permitsNativeFleet
    split
    · trivial
    · exact ⟨normal, trivial⟩
  · unfold Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun i r found => ⟨r, found, rfl, rfl⟩, ?_, ?_⟩
      · rintro i ⟨kind, addr⟩ effect impossible
        cases kind <;> cases impossible
      · rintro i ⟨kind, addr⟩ impossible
        cases kind <;> cases impossible

/-- The buffered frame is timely, exact and stamped in the current active mode.
A transient crash is not permission to discard it. -/
theorem timelyCrashedReadyNotDiscarded (merge : OpaqueMerge.State) (next : State) :
    ¬ Step {} (buffered merge) .daemon (.discardReady 8) next := by
  intro step
  cases step
  exact (‹¬ ∃ frame, ({} : Rules).deferReady (buffered merge) 8 frame› ⟨stored, deferBuffered merge⟩)

/-- Retaining the frame releases the global buffer and permits the clock
to pass the start deadline without forgetting the sampled arrival. -/
theorem timelyReadyIsDurableAcrossCrash (merge : OpaqueMerge.State) :
    ∃ late, Step {} (sent merge) .dispatch (.drain (.crash 0)) (crashed merge) ∧
      Step {} (crashed merge) .daemon (.ingress (.ready 8)) (buffered merge) ∧
      Step {} (buffered merge) .daemon (.retainReady 8) (retained merge) ∧
      Step {} (retained merge) .daemon (.fleet .tick) late ∧
      late.fleet.now = 5 ∧ late.native.pendingInput = none ∧
      late.native.savedReady 8 = some stored ∧ late.protectedReady 8 := by
  obtain ⟨down, raw⟩ := crashAndIntake merge
  refine ⟨_, down, raw, .retainReady _ _ _ rfl (deferBuffered merge), tick _ rfl rfl trivial,
    rfl, rfl, rfl, ⟨stored, rfl, ?_⟩⟩
  exact validBuffered merge

#print axioms timelyCrashedReadyNotDiscarded
#print axioms timelyReadyIsDurableAcrossCrash

end Engine.V7.RuleRunner.ReadyRecoveryControl
