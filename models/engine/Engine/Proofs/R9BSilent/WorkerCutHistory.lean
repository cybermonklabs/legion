import Engine.Proofs.R9.ModeEpoch

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private def WorkerCutFrame (s t : RuleRunner.State) : Prop :=
  ∀ issue fence, t.native.drain.workerCuts (issue, fence) ≠ s.native.drain.workerCuts (issue, fence) →
    (∃ row, (world s).dispatch.issues issue = some row ∧ row.modeEpoch + 1 = fence) ∧
    ∃ row, (world t).dispatch.issues issue = some row ∧ row.modeEpoch = fence

private theorem sameWorkerCuts {s t : RuleRunner.State}
    (equal : t.native.drain.workerCuts = s.native.drain.workerCuts) : WorkerCutFrame s t :=
  fun _ _ changed => (changed (congrFun equal _)).elim

private theorem workerFreezeChangeScope {s : NativeDrain.State} {f : TimedFleet.State}
    {issue fence query generation : Nat}
    (changed : (s.freezeWorkers f issue fence).workerCuts (query, generation) ≠
      s.workerCuts (query, generation)) : query = issue ∧ generation = fence := by
  by_cases same : (query, generation) = (issue, fence)
  · exact Prod.mk.inj same
  · exact (changed (by simp [NativeDrain.State.freezeWorkers] <;> split <;> simp [put, same])).elim

private theorem nativeWorkerCutFrame {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p (.drain e) t) : WorkerCutFrame s t := by
  cases step
  expose_names
  cases move <;> try exact sameWorkerCuts rfl
  case fence =>
    expose_names
    intro query generation changed
    have exactChange : (s.native.drain.freezeWorkers s.fleet i (x.modeEpoch+1)).workerCuts (query, generation) ≠
        s.native.drain.workerCuts (query, generation) := changed
    obtain ⟨sameIssue, sameGeneration⟩ := workerFreezeChangeScope exactChange
    subst query generation
    exact ⟨⟨x, found, rfl⟩,
      { x with modeEpoch := x.modeEpoch+1, stepless := decide (old = .a2) },
      by simp [NativeDrain.reflect, NativeDrain.world, put], rfl⟩

private theorem attachedWorkerCutsProjection (s : RuleRunner.NativeState) (f : TimedFleet.State)
    (issue : Nat) (next : OpaqueModeDrain.State) (e : OpaqueModeDrain.Event) (limits : Limits)
    (configured : s.limits = some limits) :
    (s.afterAttachedMode f issue next e).drain.workerCuts =
      (s.drain.switchAttachedGrants f issue next e).workerCuts := by
  simp [RuleRunner.NativeState.afterAttachedMode, configured, NativeDrain.State.followAttached] <;> split <;> rfl

private theorem attachedWorkerCutFrame {s t : RuleRunner.State} {p e limits}
    (step : RuleRunner.Step Original s p (.mode e) t) (configured : s.native.limits = some limits) : WorkerCutFrame s t := by
  cases step
  expose_names
  intro query generation changed
  change (s.native.afterAttachedMode s.fleet _ _ _).drain.workerCuts (query, generation) ≠ _ at changed
  rw [attachedWorkerCutsProjection _ _ _ _ _ limits configured] at changed
  cases move <;> try exact (changed rfl).elim
  case fence =>
    expose_names
    have effect : (s.native.drain.freezeWorkers s.fleet issue (s.mode.epoch + 1)).workerCuts (query, generation) ≠
        s.native.drain.workerCuts (query, generation) := changed
    obtain ⟨sameIssue, sameGeneration⟩ := workerFreezeChangeScope effect
    subst query generation
    obtain ⟨row, found, stamp, _⟩ := observes
    refine ⟨⟨row, found, congrArg (· + 1) stamp⟩,
      { row with modeEpoch := s.mode.epoch+1, stepless := false }, ?_, rfl⟩
    change put (world s).dispatch.issues issue (((world s).dispatch.issues issue).map _) issue = _
    simp [found, put, RuleRunner.modeIsA2, OpaqueModeDrain.State.fence]

private theorem captureKeepsWorkerCuts (s : RuleRunner.NativeState) (f g : TimedFleet.State) (event : TimedFleet.Event) :
    (s.captureFleet f event g).drain.workerCuts = s.drain.workerCuts := by
  change (if s.limits.isSome then s.drain.afterFleet f event g else s.drain).workerCuts = _
  split <;> rfl

private theorem nativeEdgeWorkerCutFrame {s t : RuleRunner.State} {p e limits}
    (step : RuleRunner.Step Original s p e t) (config : s.native.limits = some limits) : WorkerCutFrame s t := by
  by_cases native : ∃ event, e = .drain event
  · obtain ⟨event, rfl⟩ := native
    exact nativeWorkerCutFrame step
  by_cases mode : ∃ event, e = .mode event
  · obtain ⟨event, rfl⟩ := mode
    exact attachedWorkerCutFrame step config
  cases step <;> try exact sameWorkerCuts rfl
  case fleet | admission | parent | acceptReady | recoverReady | eligibility => exact sameWorkerCuts (captureKeepsWorkerCuts _ _ _ _)
  case drain => exact (native ⟨_, rfl⟩).elim
  case mode => exact (mode ⟨_, rfl⟩).elim
  case gap =>
    unfold RuleRunner.NativeState.captureGap
    split
    · exact sameWorkerCuts rfl
    · cases ‹GapControls.Event› <;> first | exact sameWorkerCuts rfl | exact sameWorkerCuts (captureKeepsWorkerCuts _ _ _ _)
  case ingress => cases ‹RuleRunner.Ingress› <;> exact sameWorkerCuts rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact sameWorkerCuts rfl

private theorem workerCutFrameAt (r : Runner Original) (n : Nat) (limits : Limits)
    (config : (r.state n).native.limits = some limits) : WorkerCutFrame (r.state n) (r.state (n+1)) := by
  cases sender : r.senderEvent n with
  | some a => rw [((r.senderMoveAt n a).mp sender).2.1]; exact sameWorkerCuts rfl
  | none =>
    have valid := r.valid n
    rw [sender] at valid
    exact nativeEdgeWorkerCutFrame (by simpa only [Runner.policy, ite_self] using valid.1) config

/-- An existing worker-cut table entry is from an actual fence already
reflected on that issue's row. Its mode epoch cannot be in the future. -/
theorem workerCutHasInstalledFence (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue fence : Nat)
    (workers : List NativeDrain.CommittedWorker)
    (present : (r.state n).native.drain.workerCuts (issue, fence) = some workers) :
    ∃ row, (world (r.state n)).dispatch.issues issue = some row ∧ fence ≤ row.modeEpoch := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    rw [blank] at present
    cases present
  | succ n prior =>
    by_cases old : (r.state n).native.drain.workerCuts (issue, fence) = some workers
    · obtain ⟨row, known, earlier⟩ := prior old
      obtain ⟨next, found, later⟩ := R9.issueModeEpochNeverBackwards r limits configured n issue row known (n+1) (Nat.le_succ _)
      exact ⟨next, found, Nat.le_trans earlier later⟩
    · have changed : (r.state (n+1)).native.drain.workerCuts (issue, fence) ≠
          (r.state n).native.drain.workerCuts (issue, fence) := fun equal => old (equal.symm.trans present)
      obtain ⟨_, row, found, epoch⟩ := workerCutFrameAt r n limits ((r.configurationIsImmutable n).trans configured) issue fence changed
      exact ⟨row, found, Nat.le_of_eq epoch.symm⟩

/-- Staying in the addressed drain preserves its worker list: writing that
address would require crossing the exact fence from the preceding epoch. -/
theorem workerCutStaysAtSameEpoch (r : Runner Original) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits) (start finish issue generation : Nat)
    (later : start ≤ finish)
    (rows : ∀ n, start ≤ n → n < finish →
      ∃ row, (world (r.state n)).dispatch.issues issue = some row ∧ row.modeEpoch = generation) :
    (r.state finish).native.drain.workerCuts (issue, generation) =
      (r.state start).native.drain.workerCuts (issue, generation) := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => rfl
  | succ k prior =>
    have older := prior (fun j earlier before => rows j earlier (by omega))
    have same : (r.state (start+k+1)).native.drain.workerCuts (issue, generation) =
        (r.state (start+k)).native.drain.workerCuts (issue, generation) := by
      apply Classical.byContradiction
      intro changed
      obtain ⟨⟨pre, seen, era⟩, _⟩ := workerCutFrameAt r (start+k) limits (configured _) issue generation changed
      obtain ⟨row, found, stamp⟩ := rows (start+k) (by omega) (by omega)
      have equal := Option.some.inj (seen.symm.trans found)
      subst pre
      omega
    exact same.trans older

#print axioms workerCutHasInstalledFence
#print axioms workerCutStaysAtSameEpoch

end Engine.V7.Contracts.Proofs.R9BSilent
