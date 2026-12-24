import Engine.Proofs.R9.QuietSample
import Engine.Proofs.R9BSilent.AdmittedConclusion
import Engine.Proofs.R9BSilent.RestoredDrainOutcome

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet

/-- With no onward fence, a stale reader at the exact restored epoch is
retireable on every quiet sample. Urgent input cannot prevent recurrence. -/
theorem finalAbortRetiresExactReader (r : Runner Original) (daemon : DaemonService r)
    (limits : Limits) (config : ∀ k, (r.state k).native.limits = some limits)
    (abort reader stamp generation : Nat) (key : EscalationKey) (ticket : StartClock)
    (ticketKey : ticket.key = key) (ticketRole : ticket.role = .architect)
    (authored : stamp < generation)
    (frame : ∀ k > abort, (∀ j, abort < j → j < k → r.event j ≠ .retireOlder reader) →
      RuleRunner.nativeDeciderOwns (r.state k).native.drain (timed (r.state k)) key ∧
      ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = generation ∧
      (world (r.state k)).currentArchitect key reader ∧
      (timed (r.state k)).starts reader = some ticket ∧
      ((r.state k).native.drain.rows key.issue).effects (.start, reader) = some ⟨reader, .start, .a2, stamp⟩) :
    ∃ k > abort, r.event k = .retireOlder reader ∧
      (∀ j, abort < j → j < k → r.event j ≠ .retireOlder reader) := by
  classical
  have existsRetirement : ∃ k > abort, r.event k = .retireOlder reader := by
    apply Classical.byContradiction
    intro noRetirement
    obtain ⟨k, after, selected, _⟩ := r.retireWhenRecurring (abort+1) reader daemon (by
      intro lower after
      obtain ⟨quiet, later, empty⟩ := R9.nextQuietSample r limits lower config
      obtain ⟨owns, exactEra, reading, saved, queued⟩ := frame quiet (by omega)
        (fun j lo _ selected => noRetirement ⟨j, lo, selected⟩)
      have own := owns
      obtain ⟨row, found, _, _, _, _⟩ := own
      have guard : (r.state quiet).staleNativeIncumbent reader ⟨key, .architect, .running⟩ :=
        ⟨by rw [config]; rfl, rfl, owns, ticket, stamp, saved, ticketKey, ticketRole, queued, exactEra.symm ▸ authored⟩
      have pinned : r.policy quiet = Original := by simp [Runner.policy]
      have step := RuleRunner.Step.retireOlder (rules := Original) (r.state quiet) reader _ row reading.2 found (Or.inr guard)
        (by intro bad; cases bad)
      let out : RuleRunner.State := { r.state quiet with
        fleet := NativeTiming.retireOlder (timed (r.state quiet)) reader ⟨key, .architect, .running⟩ }
      have move : RuleRunner.Step (r.policy quiet) (r.state quiet) .daemon (.retireOlder reader) out := by
        rw [pinned]
        exact step
      refine ⟨quiet, later, _, move, ?_⟩
      rw [pinned]
      exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, empty])))
    exact noRetirement ⟨k, after, selected⟩
  obtain ⟨bound, later, selected⟩ := existsRetirement
  obtain ⟨k, after, _, actual, first⟩ := R9BSilent.firstWitness (fun m => r.event m = .retireOlder reader)
    (abort+1) bound ⟨bound, later, Nat.le_refl _, selected⟩
  exact ⟨k, after, actual, first⟩

#print axioms finalAbortRetiresExactReader

end Engine.V7.Contracts.Proofs.R9BDrain
