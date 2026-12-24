import Engine.Proofs.R9ADelivery.FrozenParent
import Engine.Proofs.R9ADelivery.ReopenedParent
import Engine.Proofs.R9ADelivery.ReverseFinishService

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

/-- A parent observed in a native drain either belongs to its exact
frozen cut or opened after the fence. In the latter case the actual
installed owner supplies service without inventing an old carry. -/
theorem alreadyDrainingA2SettlesParentDuty (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (fair : Temporal r)
    (coverage : R9ARecovery.AdmittedFenceCoverage r)
    {n id : Nat} {parent : ParentDutyKey}
    (first : FirstExecutable r n parent.parent (.parent parent))
    (reader : (world (r.state n)).currentArchitect parent.parent id)
    (phase : IssueDrainPhase (r.state n) parent.parent.issue .a2 .a1) :
    DeliveryOutcome r (project r input) n parent.parent (.parent parent) ∨
    LiveDepartedDuty r (project r input) n parent.parent (.parent parent) id ∨
    DutyModeDisposition r n parent.parent (.parent parent) ∨
    LegacyOwnsDeliveryDuty r (project r input) n parent.parent (.parent parent) := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  rcases runningDrainYieldsExactConclusionOrOutcome r input boot causal fair.2.1 coverage
    n parent.parent (.parent parent) id .a2 .a1 first.1.2.1 reader phase with
    delivered | ⟨fence, settled, old, res, aborted, afterFence, beforeInstall, fenced, before,
      priorCurrent, window, cutover, installed, currentAfter, grant, openRun⟩
  · exact Or.inl delivered
  by_cases priorOpen : DutyOpen (r.state fence) parent.parent (.parent parent)
  · have currentThrough := currentBetweenExactCuts r fence n parent.parent priorCurrent first.1.2.1
    have notReplaced (k : Nat) (lo : fence < k) (_ : k ≤ settled) : ¬ IssueReplaced r k parent.parent := by
      by_cases early : k ≤ n
      · exact R9.currentRunIsNotReplaced r boot k parent.parent (currentThrough k (by omega) early)
      · exact (openRun k (by omega)).2
    have disposition := frozenParentSettlesFromAlreadyDraining r boot configured afterFence beforeInstall fenced priorOpen
      priorCurrent (fun k lo hi => (window k lo hi).2.1) notReplaced (openRun settled beforeInstall).1 cutover installed
    exact Or.inr (Or.inr (Or.inl ⟨old, fence, disposition⟩))
  · obtain ⟨opened, debt, openingAfterFence, openingBeforeQuery, opening⟩ :=
      parentLastOpeningAfterA2Fence r boot afterFence beforeInstall fenced priorOpen (fun k lo _ => (openRun k lo).1)
    have blank := freshDrainHasNoRows r boot configured (last := settled) fenced (.parent parent)
      (fun _ => closedParentIsIneligible _ parent priorOpen) (fun different _ => by cases different)
      (fun k lo hi => (window k lo hi).2.1) (fun k lo hi => (window k lo hi).2.2.1)
    cases aborted with
    | false =>
      exact Or.inr (Or.inr (Or.inr (untabledOpeningTakesLegacyInstall r (project r input) boot configured
        openingAfterFence openingBeforeQuery beforeInstall fenced before opening blank window cutover rfl installed currentAfter)))
    | true =>
      have unread (k : Nat) (lo : n ≤ k) (hi : k ≤ settled) :
          ¬ ReadDuty r (project r input) k (.parent parent) parent.parent id := by
        obtain ⟨_, inDrain, epoch, _⟩ := window k (by omega) hi
        exact nativeDrainWithoutSnapshotHasNoRead r input boot configured inDrain epoch (blank k (by omega) hi).1
      rcases exactNativeInstallSettlesOpenDuty r input boot causal fair coverage first.1 reader afterFence beforeInstall
        fenced before window cutover
        (Or.inr ⟨rfl, rfl, rfl, priorOpen, (blank (fence + 1) (by omega) (by omega)).1,
          opened, debt, openingAfterFence, openingBeforeQuery, opening⟩)
        installed currentAfter grant openRun unread with delivered | departed | disposition
      · exact Or.inl delivered
      · exact Or.inr (Or.inl departed)
      · exact Or.inr (Or.inr (Or.inl disposition))

#print axioms alreadyDrainingA2SettlesParentDuty

end Engine.V7.Contracts.Proofs.R9ADelivery
