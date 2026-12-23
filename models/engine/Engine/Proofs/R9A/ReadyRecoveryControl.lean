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
  exact ⟨.drain _ rfl (.crash _ _ 0 (by decide))
    (by simp [sent, State.keepsMode]), .ingress _ _⟩

/-- The buffered frame is timely, exact and stamped in the current active mode.
A transient crash is not permission to discard it. -/
theorem timelyCrashedReadyNotDiscarded (merge : OpaqueMerge.State) (next : State) :
    ¬ Step {} (buffered merge) .daemon (.discardReady 8) next := by
  intro step
  cases step
  simp_all [buffered, crashed, sent]

#print axioms timelyCrashedReadyNotDiscarded

end Engine.V7.RuleRunner.ReadyRecoveryControl
