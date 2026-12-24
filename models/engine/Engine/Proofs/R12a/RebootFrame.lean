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
    case base =>
      cases ‹Fleet.Action› <;> try rfl
      case engine =>
        rw [TimedFleet.afterBaseEngine]
        intro reboot
        exact ordinary (congrArg (fun action => TimedFleet.Event.base (Fleet.Action.engine action)) reboot)
      all_goals unfold TimedFleet.State.afterBase; first | rfl | split <;> rfl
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

def setRecovery (s : RuleRunner.State) (snapshot : Option Fleet.State) : RuleRunner.State :=
  { s with fleet := { s.fleet with recoverySnapshot := snapshot } }

def retainRecovery (s : RuleRunner.State) (snapshot : Fleet.State) : RuleRunner.State :=
  setRecovery s (some snapshot)

#print axioms setRecovery
#print axioms retainRecovery

/-- These are the engine edges used after the grant in the two reboot
    continuations. Sender-only edges have their own transport below. -/
def GrantRecoveryEvent : RuleRunner.Event → Prop
  | .fleet (.start ..) | .fleet (.send _) | .fleet .tick
  | .fleet (.base (.terminal (.submit _))) | .fleet (.base (.terminal (.answer _)))
  | .fleet (.base (.admission (.release _)))
  | .ingress _ | .acceptReady _ | .applyStop _ => True
  | _ => False

private theorem recoveryFleetOrdinary {e : TimedFleet.Event}
    (label : GrantRecoveryEvent (.fleet e)) : e ≠ .base (.engine (.engine .reboot)) := by
  intro same
  subst e
  exact label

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
  case native =>
    exact .native (retainTimedRecovery (by assumption) (recoveryFleetOrdinary label) snapshot) (by assumption)
  case observed observed => cases observed <;> exact label.elim

/-- The native guard of each recovery event does not read the recovery
    snapshot, so retaining the snapshot keeps the guard. -/
private theorem retainNative {rules : RuleRunner.Rules} {s : RuleRunner.State} {e : TimedFleet.Event}
    {t : TimedFleet.State} (label : GrantRecoveryEvent (.fleet e)) (snapshot : Fleet.State)
    (native : rules.permitsNativeFleet s e t) :
    rules.permitsNativeFleet (retainRecovery s snapshot) e { t with recoverySnapshot := some snapshot } := by
  cases e with
  | base action =>
    cases action with
    | terminal event => cases event <;> first | exact label.elim | exact native
    | admission event => cases event <;> first | exact label.elim | exact native
    | _ => exact label.elim
  | start | send | tick => exact native
  | _ => exact label.elim

theorem retainRecoveryStep {rules : RuleRunner.Rules} {s t p e}
    (selection : rules.fleet = .original ∨ rules.fleet = .skipsArchitectRecovery)
    (admission : rules.admission = .original) (parent : rules.parent = .original)
    (step : RuleRunner.Step rules s p e t) (label : GrantRecoveryEvent e)
    (snapshot : Fleet.State) :
    RuleRunner.Step rules (retainRecovery s snapshot) p e (retainRecovery t snapshot) := by
  cases step <;> try exact label.elim
  case fleet =>
    have nativeKept := retainNative label snapshot ‹rules.permitsNativeFleet s _ _›
    exact .fleet _ (retainAudit selection (by assumption) (recoveryFleetOrdinary label) snapshot)
      (by assumption) (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)
  case admission =>
    have actual := ‹AdmissionControls.MoveWith rules.admission _ _ _ _›
    rw [admission] at actual
    have transported := retainAdmission actual label snapshot
    have nativeKept := retainNative label snapshot ‹rules.permitsNativeFleet s _ _›
    rw [← admission] at transported
    exact .admission _ transported (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption) (by assumption)
  case parent =>
    have actual := ‹ParentCapacityControls.MoveWith rules.parent _ _ _ _›
    rw [parent] at actual
    have transported := retainParent actual label snapshot
    have nativeKept := retainNative label snapshot ‹rules.permitsNativeFleet s _ _›
    rw [← parent] at transported
    exact .parent _ transported (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption)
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
