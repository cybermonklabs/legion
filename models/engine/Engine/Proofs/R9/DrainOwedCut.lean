import Engine.Contracts
import Engine.NativeDrainControls

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def grantCut (merge : OpaqueMerge.State) : RuleRunner.State := RuleRunner.grantLaunchState merge 4

def firstDrainCut (merge : OpaqueMerge.State) : RuleRunner.State :=
  let before := grantCut merge
  { before with
    fleet := NativeDrain.reflect before.fleet 0 row .a2 1
    native := { before.native with
      drain := before.native.drain.setControl 0 { phase := .draining .a2 .a1, epoch := 1 } }
    gap := before.gap.map fun cursor => { cursor with published := cursor.published + 1 } }

private theorem fenceStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (grantCut merge) .dispatch (.drain (.fence 0 .a1)) (firstDrainCut merge) :=
  .drain _ rfl (.fence _ _ 0 row .a2 .a1 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h)))

private theorem notOwnedAtCut (merge : OpaqueMerge.State) :
    ¬ RuleRunner.nativeDeciderOwns (firstDrainCut merge).native.drain (firstDrainCut merge).fleet key := by
  rintro ⟨_, _, _, _, active, _⟩
  cases active

private theorem noGrantCutChoice (merge : OpaqueMerge.State) (since : Nat) :
    ¬ (firstDrainCut merge).native.choice.candidate key since := by
  intro c
  -- Every capture through the grant cut either keeps an earlier marker or
  -- newly owes a choice to a live architect. There is no such attempt yet.
  rcases c with ⟨c, _⟩ | ⟨⟨_, attempt, _, impossible⟩, _, _, _⟩
  · rcases c with ⟨c, _⟩ | ⟨⟨_, attempt, _, impossible⟩, _, _, _⟩
    · rcases c with ⟨c, _⟩ | ⟨⟨_, attempt, _, impossible⟩, _, _, _⟩
      · rcases c with ⟨c, _⟩ | ⟨⟨_, attempt, _, impossible⟩, _, _, _⟩
        · exact c
        · cases impossible
      · cases impossible
    · cases impossible
  · cases impossible

/-- Boot, create, publish eligibility, reserve, grant, and fence. No launch
has yet been attempted; the issue keeps the committed slot on the fence. -/
theorem bootToFirstDrainCut (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (firstDrainCut merge) :=
  .next (.next (.next (.next (.next .initial (RuleRunner.grantLaunchStep merge 0 (by decide)))
    (RuleRunner.grantLaunchStep merge 1 (by decide))) (RuleRunner.grantLaunchStep merge 2 (by decide)))
    (RuleRunner.grantLaunchStep merge 3 (by decide))) (fenceStep merge)

/-- The old classification fails on the actual drain cut, independently of
which legal continuation follows it. A future finish cannot change an arm
whose first prerequisite already fails at the cut itself. -/
theorem firstDrainCutFailsOldClassification (r : Runner Original) (b : Boundary)
    (merge : OpaqueMerge.State) (n : Nat) (cut : r.state n = firstDrainCut merge) :
    ¬ (ExecutableDuty r b n key ∨ LiveRelease r n key ∨
      ∃ ask, CurrentWait (r.state n) key ask ∧ (world (r.state n)).dispatch.personAnswers ask = none) := by
  intro classified
  have noWait : ∀ ask, ¬ CurrentWait (firstDrainCut merge) key ask := by
    rintro _ ⟨_, impossible, _⟩
    cases impossible
  rcases classified with executable | release | ⟨ask, wait, _⟩
  · unfold ExecutableDuty at executable
    rcases executable with grant | architect | pending | wait | terminal | work | live | worker | choice
    · unfold PendingGrant at grant
      rw [cut] at grant
      obtain ⟨res, held, _, _, _, unanswered, _⟩ := grant
      change res ∈ ([⟨3, key, ⟨1, 0⟩, .needsGrant⟩] : List Admission.Reservation) at held
      have same : res = (⟨3, key, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation) := by simpa using held
      subst res
      cases unanswered
    · exact notOwnedAtCut merge (cut ▸ architect.1.2.2)
    · rw [cut] at pending
      obtain ⟨_, _, impossible, _⟩ := pending
      cases impossible
    · obtain ⟨ask, wait, _⟩ := wait
      exact noWait ask (cut ▸ wait)
    · rw [cut] at terminal
      obtain ⟨_, _, impossible, _⟩ := terminal
      cases impossible
    · rw [cut] at work
      obtain ⟨_, _, impossible, _⟩ := work
      cases impossible
    · rw [cut] at live
      obtain ⟨_, ⟨_, impossible⟩, _⟩ := live
      cases impossible
    · obtain ⟨_, owed, _⟩ := worker
      exact notOwnedAtCut merge (cut ▸ owed.2.2.2.1)
    · unfold PendingChoice at choice
      rw [cut] at choice
      obtain ⟨since, candidate, _⟩ := choice
      exact noGrantCutChoice merge since candidate
  · unfold LiveRelease at release
    rw [cut] at release
    obtain ⟨_, _, _, _, impossible, _⟩ := release
    cases impossible
  · exact noWait ask (cut ▸ wait)

#print axioms firstDrainCut
#print axioms bootToFirstDrainCut
#print axioms firstDrainCutFailsOldClassification

end Engine.V7.Contracts.Proofs.R9
