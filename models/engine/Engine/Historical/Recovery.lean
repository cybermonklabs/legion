import Engine.Historical.ChargedProgress

namespace Engine.Charged

inductive RecoveryAction where
  | none | startArchitect (epoch : Nat) | requestPersonAsk
  deriving DecidableEq, Repr

structure ArchitectRecovery where
  status : IssueStatus := .in_progress
  epoch : Nat := 0
  liveEpoch : Option Nat := none
  personWait : Bool := false
  restartsLeft : Nat := 0
  window : Window := {}

def ArchitectRecovery.next (r : ArchitectRecovery) : RecoveryAction :=
  if r.status ≠ .in_progress ∨ r.personWait = true ∨ r.liveEpoch = some r.epoch then .none
  else if r.restartsLeft = 0 then .requestPersonAsk else .startArchitect r.epoch

-- Recording an empty end consumes a restart, not the issue's quiet clock.
def ArchitectRecovery.emptyEnd (r : ArchitectRecovery) (endedEpoch : Nat) : ArchitectRecovery :=
  if r.liveEpoch = some endedEpoch ∧ endedEpoch = r.epoch then
    { r with liveEpoch := none, restartsLeft := r.restartsLeft - 1 }
  else r

theorem emptyEndPreservesDeadline (r : ArchitectRecovery) (endedEpoch : Nat) :
    (r.emptyEnd endedEpoch).window = r.window := by
  unfold ArchitectRecovery.emptyEnd
  split <;> rfl

theorem architectRecoveryControls :
    let r : ArchitectRecovery := {
      epoch := 4, liveEpoch := some 4, restartsLeft := 1
      window := { epoch := 4, quietAge := 7 } }
    let ended := r.emptyEnd 4
    ({ r with liveEpoch := some 3 } : ArchitectRecovery).next = .startArchitect 4 ∧
      (r.emptyEnd 3).restartsLeft = 1 ∧ ended.next = .requestPersonAsk ∧
      (ended.window.observe 4 .tick).quietAge = 8 ∧
      ({ ended with personWait := true } : ArchitectRecovery).next = .none :=
  ⟨rfl, rfl, rfl, rfl, rfl⟩

/-- Broken control: a session-only timer is discarded after the only architect
    ends. Even though time passes, no issue age or threshold advances. -/
private def sessionBound : Monitor :=
  ⟨fun _ => {}, fun _ => .in_progress, fun _ => false, fun _ => false⟩

theorem droppingDeadlineWithSessionFailsP1 :
    (∀ t, ¬ Due sessionBound 1 1 t) ∧ ¬ P1 sessionBound := by
  refine ⟨?_, ?_⟩
  · intro t due
    rcases due with low | low <;> exact (by decide : ¬ 1 ≤ 0) low
  · rintro ⟨t, stopped⟩
    change (.in_progress : IssueStatus) = .done ∨ false = true ∨ false = true at stopped
    rcases stopped with done | ask | stop <;> contradiction

end Engine.Charged
