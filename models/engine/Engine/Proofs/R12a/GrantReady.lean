import Engine.NativeDrainControls
import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 TimedFleet RuleRunner

private def key : EscalationKey := ⟨0, 0⟩
private def ticket : StartClock := ⟨key, .architect, 1⟩
private def pending : Attempt := ⟨key, .architect, .pending⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }

/-- The same numbered start really arrives at the daemon; this is the next
sample after the shared configured reserve, grant, intent, and send prefix. -/
def architectBuffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := grantLaunchState merge 6
  { s with native := { s.native with pendingInput := some (.ready 3) } }

private def runtimeAnswer (s : RuleRunner.State) : World :=
  let w := world s
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 3 (some { pending with phase := .running })
    architectAuthority := put w.daemon.architectAuthority key (some 3) } }

def architectRunning (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := architectBuffered merge
  let f := NativeTiming.acceptReady s.fleet 3 ticket (runtimeAnswer s)
  { s with fleet := f
           native := { s.native.captureFleet s.fleet (.connected 3) f with pendingInput := none } }

theorem architectReadyFromSent (merge : OpaqueMerge.State) :
    Step Original (grantLaunchState merge 6) .daemon (.ingress (.ready 3)) (architectBuffered merge) ∧
    Step Original (architectBuffered merge) .daemon (.acceptReady 3) (architectRunning merge) ∧
    (world (architectRunning merge)).currentArchitect key 3 := by
  let s := architectBuffered merge
  let t := architectRunning merge
  have receives : Move (world s) .daemon (.receiveRunning 3) (runtimeAnswer s) :=
    .receiveRunning _ 3 pending row rfl rfl rfl rfl rfl
  have drain : Original.permitsDrainFleet s (.connected 3) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.connected 3) t.fleet .original
    refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> cases queued
    · rintro i ⟨kind, id⟩ taken
      cases kind <;> try cases taken
      have atId : id = 3 := by
        by_cases same : id = 3
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at taken
      subst id
      have atIssue : i = 0 := by
        change decide (0 = i ∧ some ({ pending with phase := .running }) = some ({ pending with phase := .running })) = true at taken
        simpa [eq_comm] using taken
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect queued
      have exact := Option.some.inj queued
      subst effect
      exact ⟨row, rfl, Or.inl ⟨by decide, rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
  refine ⟨.ingress _ _ rfl, ?_, rfl, rfl⟩
  exact .acceptReady _ 3 ticket (runtimeAnswer s) rfl ⟨rfl, rfl, rfl⟩ rfl
    ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, Or.inr (Rules.permitsEpochZero _ _ _ rfl)⟩
    (by decide) receives (by intro _ missing; cases missing) drain

#print axioms architectReadyFromSent

end Engine.V7.Contracts.Proofs.R12a
