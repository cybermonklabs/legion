import Engine.Proofs.R12b.GitIndependence
import Engine.Proofs.R12b.GitSettled
import Engine.Proofs.R12b.GitScript

namespace Engine.V7.Proofs.R12b.GitTrace

open Engine.V6 Contracts

private theorem fairRun (reads : Bool) : Temporal (run reads) := by
  have noRelease : ReleaseOperatorService (run reads) := by
    intro n episode active _
    change (fleet (stateAt n)).release = .active episode at active
    rw [releaseStaysReady] at active
    cases active
  apply temporalFromQuietTail (finish := 17) (clock := runClock reads) (release := noRelease) (unattached := rfl)
  intro k later
  obtain ⟨n, rfl⟩ := Nat.exists_eq_add_of_le later
  rw [Nat.add_comm 17 n]
  change QuietAt (if n + 17 < 0 then Original else gitRules reads) (stateAt (n + 17)) (senderAt (n + 17))
  rw [ite_eq_right (Nat.not_lt_zero _), stateAtTail, senderAtTail]
  exact stoppedTailQuiet reads n

private theorem oneGitFault : SingleFault (gitRules true) := by
  unfold SingleFault
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inl ⟨by decide, ?_⟩
  intro q h
  simp [gitRules] at h
  subst q
  exact id

private def ticket : TimedFleet.StartClock := ⟨startKey, .architect, 1⟩

private theorem sendAtFork (reads : Bool) : StartSent (run reads) 5 3 startKey := ⟨rfl, rfl, rfl⟩

private theorem pendingAtFork (reads : Bool) : PendingStart ((run reads).state 5) 3 ticket :=
  ⟨rfl, rfl, rfl, rfl⟩

private theorem differentBase (reads : Bool) :
    ((run reads).state 5).merge.base.revision ≠ baseMoved.base.revision := by
  intro h
  exact Nat.noConfusion (congrArg OpaqueMerge.BaseRevision.id h)

private theorem sendNotMerge (reads : Bool) (e : OpaqueMerge.Event) : (run reads).event 5 ≠ .merge e := by
  intro h
  cases h

private theorem movedBaseBlocks : ¬ (run true).stepWithMerge 5 baseMoved := by
  intro wouldSend
  have step : RuleRunner.Step (gitRules true) { (run true).state 5 with merge := baseMoved }
      .daemon (.fleet (.send 3)) { (run true).state 6 with merge := baseMoved } := wouldSend.1
  have zero := gitReadingSendRequiresZero step
  exact Nat.noConfusion (congrArg OpaqueMerge.BaseRevision.id zero)

/-- §8: the same booted fair run succeeds at the actual revision in both
policies. Changing only the train observation leaves the original native
send unchanged and makes the exact same successor impossible in the mutant. -/
theorem exactGitReadControl : r12_24_readsGit := by
  have originalRule := originalNoGitRead (run false)
  have badRule : ¬ NoGitRead (run true) := fun rule =>
    movedBaseBlocks (rule 5 rfl (sendNotMerge true) baseMoved)
  refine ⟨oneGitFault, (fun r _ _ _ _ => originalNoGitRead r),
    run false, run true, sharedInput, sharedInput, 5, ⟨3, ticket, baseMoved⟩,
    runBoots false, runBoots true, runCausal false, runCausal true,
    rfl, ?_, ?_, ?_, ?_, fairRun false, fairRun true,
    ⟨pendingAtFork false, differentBase false⟩, ⟨pendingAtFork true, differentBase true⟩,
    ⟨sendAtFork false, originalRule 5 rfl (sendNotMerge false) baseMoved⟩,
    ⟨sendAtFork true, movedBaseBlocks⟩, originalRule, badRule⟩
  · exact ⟨rfl, rfl, fun _ _ => rfl, by intro impossible; cases impossible⟩
  · exact ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
      fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩
  · intro _ _
    exact ⟨rfl, rfl⟩
  · intro _ _
    exact ⟨rfl, rfl, rfl⟩

#print axioms exactGitReadControl

end Engine.V7.Proofs.R12b.GitTrace
