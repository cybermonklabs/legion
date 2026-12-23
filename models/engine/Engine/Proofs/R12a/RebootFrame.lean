import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a.StartFork

open TimedFleet

/-- An ordinary edge leaves the snapshot written by the most recent reboot
    unchanged. This strengthens the timed runner's erasure correspondence
    to the exact destination needed to join a composed tape. -/
theorem retainTimedRecovery {s t : TimedFleet.State} {p e}
    (step : TimedFleet.Step s p e t)
    (ordinary : e ≠ .base (.engine (.engine .reboot)))
    (snapshot : Fleet.State) :
    TimedFleet.Step { s with recoverySnapshot := some snapshot } p e
      { t with recoverySnapshot := some snapshot } := by
  obtain ⟨next, stepped, same⟩ := step.rebaseRecovery (some snapshot)
  have keeps {a b : TimedFleet.State} (move : TimedFleet.Step a p e b) :
      b.recoverySnapshot = a.recoverySnapshot := by
    cases move <;> try rfl
    case base a _ action after _ _ _ =>
      cases action <;> try rfl
      case engine core =>
        rw [TimedFleet.State.afterBaseEngine a core after]
        intro reboot
        exact ordinary (congrArg (fun action => TimedFleet.Event.base (Fleet.Action.engine action)) reboot)
      all_goals unfold TimedFleet.State.afterBase; split <;> rfl
  have actual := keeps stepped
  have restored := congrArg (fun a : TimedFleet.State => { a with recoverySnapshot := some snapshot }) same
  change { next with recoverySnapshot := some snapshot } = _ at restored
  have sameNext : { next with recoverySnapshot := some snapshot } = next := by
    cases next
    cases actual
    rfl
  rw [sameNext] at restored
  exact restored ▸ stepped

#print axioms retainTimedRecovery

def retainRecovery (s : RuleRunner.State) (snapshot : Fleet.State) : RuleRunner.State :=
  { s with fleet := { s.fleet with recoverySnapshot := some snapshot } }

/-- These are the engine edges used after the grant in the two reboot
    continuations. Sender-only edges have their own transport below. -/
def GrantRecoveryEvent : RuleRunner.Event → Prop
  | .fleet (.start ..) | .fleet (.send _) | .fleet .tick
  | .fleet (.base (.terminal (.submit _))) | .fleet (.base (.terminal (.answer _)))
  | .fleet (.base (.admission (.release _)))
  | .ingress _ | .acceptReady _ | .applyStop _ => True
  | _ => False

private theorem recoveryFleetOrdinary {e : TimedFleet.Event}
    (label : GrantRecoveryEvent (.fleet e)) : e ≠ .base (.engine (.engine .reboot)) :=
  fun h => h ▸ label

private theorem retainAudit {v s t p e}
    (selection : v = Audit.Variant.original ∨ v = .skipsArchitectRecovery)
    (move : Audit.MoveWith v s p e t) (ordinary : e ≠ .base (.engine (.engine .reboot)))
    (snapshot : Fleet.State) :
    Audit.MoveWith v { s with recoverySnapshot := some snapshot } p e
      { t with recoverySnapshot := some snapshot } := by
  rcases selection with rfl | rfl
  · exact .native (retainTimedRecovery (Audit.originalStep move) ordinary snapshot)
  · cases move <;> try contradiction
    case native actual => exact .native (retainTimedRecovery actual ordinary snapshot)
    case skipsArchitectRecovery =>
      exact .skipsArchitectRecovery _ _ _ _ rfl
        (retainTimedRecovery (by assumption) ordinary snapshot)
    all_goals cases ‹Audit.CloseEvidenceWith .skipsArchitectRecovery _ _›

private theorem retainAdmission {s t p e}
    (move : AdmissionControls.MoveWith .original s p e t)
    (label : GrantRecoveryEvent (.fleet e)) (snapshot : Fleet.State) :
    AdmissionControls.MoveWith .original { s with recoverySnapshot := some snapshot } p e
      { t with recoverySnapshot := some snapshot } := by
  cases move <;> try contradiction
  case native actual => exact .native (retainTimedRecovery actual (recoveryFleetOrdinary label) snapshot)
  case observed observed => cases observed <;> exact label.elim

private theorem retainParent {s t p e}
    (move : ParentCapacityControls.MoveWith .original s p e t)
    (label : GrantRecoveryEvent (.fleet e)) (snapshot : Fleet.State) :
    ParentCapacityControls.MoveWith .original { s with recoverySnapshot := some snapshot } p e
      { t with recoverySnapshot := some snapshot } := by
  cases move <;> try contradiction
  case native actual kept =>
    exact .native (retainTimedRecovery actual (recoveryFleetOrdinary label) snapshot) kept
  case observed observed => cases observed <;> exact label.elim

theorem retainRecoveryStep {rules : RuleRunner.Rules} {s t p e}
    (selection : rules.fleet = .original ∨ rules.fleet = .skipsArchitectRecovery)
    (admission : rules.admission = .original) (parent : rules.parent = .original)
    (step : RuleRunner.Step rules s p e t) (label : GrantRecoveryEvent e)
    (snapshot : Fleet.State) :
    RuleRunner.Step rules (retainRecovery s snapshot) p e (retainRecovery t snapshot) := by
  cases step <;> try exact label.elim
  case fleet s move mode untracked permits kept native drain =>
    exact .fleet _ (retainAudit selection move (recoveryFleetOrdinary label) snapshot)
      mode untracked permits kept native drain
  case admission s move mode untracked permits kept native drain =>
    rw [admission] at move
    have transported := retainAdmission move label snapshot
    rw [← admission] at transported
    exact .admission _ transported mode untracked permits kept native drain
  case parent s move mode untracked permits kept native drain =>
    rw [parent] at move
    have transported := retainParent move label snapshot
    rw [← parent] at transported
    exact .parent _ transported mode untracked permits kept native drain
  case ingress => exact .ingress _ _ (by assumption)
  case acceptReady =>
    exact .acceptReady _ _ _ _ (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)
  case applyStop => exact .applyStop _ _ (by assumption)

theorem retainRecoveryComposed {rules : RuleRunner.Rules} {s t p e action before after}
    (selection : rules.fleet = .original ∨ rules.fleet = .skipsArchitectRecovery)
    (admission : rules.admission = .original) (parent : rules.parent = .original)
    (step : ComposedStep rules s before p e action t after)
    (label : action = none → GrantRecoveryEvent e) (snapshot : Fleet.State) :
    ComposedStep rules (retainRecovery s snapshot) before p e action (retainRecovery t snapshot) after := by
  cases action with
  | none =>
    exact ⟨retainRecoveryStep selection admission parent step.1 (label rfl) snapshot, step.2.1, step.2.2⟩
  | some action =>
    obtain ⟨rfl, ⟨rfl, sent⟩, urgent⟩ := step
    refine ⟨rfl, ⟨rfl, ?_⟩, urgent⟩
    cases sent <;> first | constructor <;> assumption | contradiction

#print axioms retainRecoveryStep
#print axioms retainRecoveryComposed

end Engine.V7.Contracts.Proofs.R12a.StartFork
