import Engine.NativeTimingControls
import Engine.Contracts

namespace Engine.V7.Proofs.R12b.UncommittedGrant

open Engine.V6 Contracts TimedFleet

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def reservation : Admission.Reservation := ⟨3, key, row.row.basis, .needsGrant⟩
private def ticket : StartClock := ⟨key, .architect, 1⟩
private def attempt : Attempt := ⟨key, .architect, .pending⟩
def rules : Rules := { fleet := .startsBeforeGrant }

private def reserved (merge : OpaqueMerge.State) := RuleRunner.grantLaunchState merge 3

private def stagedFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := reserved merge
  let w := { (world s) with daemon := { (world s).daemon with
    attempts := put (world s).daemon.attempts 8 (some attempt) } }
  { s.fleet with
    starts := put s.fleet.starts 8 (some ticket)
    fleet := { (fleet s) with engine := { (fleet s).engine with world := w } } }

private def staged (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := reserved merge
  let t := stagedFleet merge
  { s with fleet := t, native := s.native.captureFleet s.fleet (.start key 8) t }

private theorem issued (merge : OpaqueMerge.State) : (reserved merge).fleet.grantInFlight key :=
  ⟨reservation, List.mem_cons_self .., rfl, rfl, rfl, rfl, row, rfl, rfl⟩

private theorem noLive (merge : OpaqueMerge.State) : ¬ LiveOrReplacing (world (reserved merge)) key := by
  rintro ⟨_, _, prior, _⟩
  cases prior

private theorem noOpenWait (merge : OpaqueMerge.State) : ¬ (world (reserved merge)).openPersonWait key := by
  rintro ⟨_, _, wait, _⟩
  cases wait

private theorem capturesIntent (merge : OpaqueMerge.State) :
    rules.permitsDrainFleet (reserved merge) (.start key 8) (stagedFleet merge) := by
  let s := reserved merge
  let t := stagedFleet merge
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    change (if decide (8 = id ∧ 0 = i ∧ s.fleet.starts id = none) &&
      (t.starts id).any (fun current => decide (current.key = key)) then _ else none) = some effect at captured
    by_cases exactId : id = 8
    · subst id
      by_cases exactIssue : i = 0
      · subst i
        have same : (⟨8, .start, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
        subst effect
        exact ⟨rfl, rfl, row, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩
      · simp [Ne.symm exactIssue] at captured
    · simp [Ne.symm exactId] at captured
  · rintro _ ⟨kind, _⟩ wrote
    cases kind <;> cases wrote

/-- The configured mutant can write a real native start ticket against the
same durable unanswered grant, without treating the pending slot as granted. -/
theorem configuredStartBeforeGrant (merge : OpaqueMerge.State) :
    ∃ next, RuleRunner.Step rules (RuleRunner.grantLaunchState merge 3) .daemon (.fleet (.start key 8)) next ∧
      (timed next).pending 8 ticket ∧ (fleet next).grantReplies 3 = none := by
  have stage : Audit.MoveWith .startsBeforeGrant (reserved merge).fleet .daemon (.start key 8) (stagedFleet merge) :=
    .startsBeforeGrant _ key 8 rfl (issued merge) ⟨0, rfl⟩ (List.mem_cons_self ..) (Nat.le_refl 0)
      (noLive merge) (noOpenWait merge) rfl rfl rfl rfl
  exact ⟨staged merge, .fleet _ stage (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial, rules.permitsEpochZero _ _ rfl, Or.inl ⟨row, rfl, rfl, rfl, rfl, rfl⟩⟩
    (capturesIntent merge), ⟨rfl, rfl, rfl⟩, rfl⟩

#print axioms configuredStartBeforeGrant

end Engine.V7.Proofs.R12b.UncommittedGrant
