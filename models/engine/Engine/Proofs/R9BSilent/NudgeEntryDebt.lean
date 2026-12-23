import Engine.Proofs.R9.WakeLedgerFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private def EntryFrame (s t : RuleRunner.State) : Prop :=
  ∀ issue owed entry, t.native.dutyDrain.workerNudges (issue, owed) = some entry →
    (∃ prior, s.native.dutyDrain.workerNudges (issue, owed) = some prior ∧ prior.source = entry.source) ∨
    (world t).dispatch.obligations owed = some entry.source.clock

private theorem tableEntryFrame {s t : RuleRunner.State}
    (same : t.native.dutyDrain.workerNudges = s.native.dutyDrain.workerNudges) : EntryFrame s t :=
  fun i id x found => Or.inl ⟨x, (congrFun same (i, id)).symm.trans found, rfl⟩

private theorem installedEntryKeepsSource (before after : NativeDutyDrain.State) (f : TimedFleet.State)
    (issue fence generation query owed : Nat) (entry : NativeDutyDrain.InheritedWorkerNudge)
    (found : (before.installWorkerNudges after f issue fence generation).workerNudges (query, owed) = some entry) :
    ∃ prior, before.workerNudges (query, owed) = some prior ∧ prior.source = entry.source := by
  simp only [NativeDutyDrain.State.installWorkerNudges] at found
  split at found
  · exact ⟨entry, found, rfl⟩
  · cases old : before.workerNudges (query, owed) with
    | none => rw [old] at found; cases found
    | some prior =>
      simp only [old, Option.bind] at found
      split at found
      · cases found
      · split at found
        · have same : { prior with installed := some generation } = entry := Option.some.inj found
          have unchanged := congrArg NativeDutyDrain.InheritedWorkerNudge.source same
          exact ⟨prior, rfl, unchanged⟩
        · exact ⟨prior, rfl, congrArg NativeDutyDrain.InheritedWorkerNudge.source (Option.some.inj found)⟩

private theorem modeActionEntryOrigin (s : RuleRunner.State) (issue epoch query owed : Nat)
    (phase : OpaqueModeDrain.Phase) (action : Option (Option OpaqueModeDrain.Mode))
    (entry : NativeDutyDrain.InheritedWorkerNudge)
    (found : (Original.afterDutyDrain s issue phase epoch action).workerNudges (query, owed) = some entry) :
    ∃ prior, s.native.dutyDrain.workerNudges (query, owed) = some prior ∧ prior.source = entry.source := by
  unfold RuleRunner.Rules.afterDutyDrain at found
  split at found
  · exact ⟨entry, found, rfl⟩
  · cases phase with
    | active old =>
      cases old <;> cases action <;> first
      | exact ⟨entry, found, rfl⟩
      | rename_i next; cases next <;> exact ⟨entry, found, rfl⟩
    | draining old target =>
      cases action with
      | none => exact ⟨entry, found, rfl⟩
      | some picked => cases picked <;> exact installedEntryKeepsSource _ _ _ _ _ _ _ _ _ found

private theorem cancellationEntryFrame {d d' : NativeDrain.State} {f g : TimedFleet.State}
    {p issue worker source successor} (move : NativeDrain.Step d f p (.cancelWorkerReservation issue worker source successor) d' g)
    (owed : Nat) (names : successor = some owed) :
    (NativeDrain.world g).dispatch.obligations owed = some source.clock := by
  subst successor
  cases move
  simp [NativeDrain.writeWorkerRedecision, NativeDrain.writeObligation, NativeDrain.world, put]

private theorem nativeEntryFrame {s t : RuleRunner.State} {p event}
    (step : RuleRunner.Step Original s p (.drain event) t) : EntryFrame s t := by
  intro query owed entry found
  cases step
  expose_names
  cases event <;> try exact Or.inl ⟨entry, found, rfl⟩
  case fence | finishSwitch | abortSwitch => exact Or.inl (modeActionEntryOrigin _ _ _ _ _ _ _ _ found)
  case transfer =>
    cases move
    cases identified
    simp only [RuleRunner.Rules.afterNativeDutyDrain] at found
    split at found
    · exact Or.inl ⟨entry, found, rfl⟩
    · exact Or.inl ⟨entry, found, rfl⟩
  case cancelWorkerReservation owner worker source successor =>
    cases identified
    cases successor with
    | none => exact Or.inl ⟨entry, found, rfl⟩
    | some id =>
      simp only [RuleRunner.Rules.afterNativeDutyDrain] at found
      split at found
      · exact Or.inl ⟨entry, found, rfl⟩
      · cases stamp : source.nudge with
        | none =>
          exact Or.inl ⟨entry, by simpa only [NativeDutyDrain.State.seedWorkerNudge, stamp, NativeDutyDrain.State.inherit] using found, rfl⟩
        | some stamp =>
          simp only [NativeDutyDrain.State.seedWorkerNudge, stamp, NativeDutyDrain.State.inherit] at found
          change put s.native.dutyDrain.workerNudges (issue, id) (some ⟨worker, source, _, none⟩) (query, owed) = some entry at found
          by_cases scope : (query, owed) = (issue, id)
          · have idEq := congrArg Prod.snd scope
            have same := Option.some.inj (by simpa [put, scope] using found)
            subst entry
            exact Or.inr (cancellationEntryFrame move owed (congrArg some idEq.symm))
          · exact Or.inl ⟨entry, by simpa [put, scope] using found, rfl⟩

private theorem attachedEntryFrame {s t : RuleRunner.State} {p event}
    (step : RuleRunner.Step Original s p (.mode event) t) : EntryFrame s t := by
  intro query owed entry found
  cases step
  cases event <;> try exact Or.inl ⟨entry, found, rfl⟩
  all_goals exact Or.inl (modeActionEntryOrigin _ _ _ _ _ _ _ _ found)

private theorem everyEntryFrame {s t : RuleRunner.State} {p event}
    (step : RuleRunner.Step Original s p event t) : EntryFrame s t := by
  by_cases native : ∃ e, event = .drain e
  · obtain ⟨e, rfl⟩ := native
    exact nativeEntryFrame step
  by_cases attached : ∃ e, event = .mode e
  · obtain ⟨e, rfl⟩ := attached
    exact attachedEntryFrame step
  cases step <;> try exact tableEntryFrame rfl
  case mode => exact (attached ⟨_, rfl⟩).elim
  case drain => exact (native ⟨_, rfl⟩).elim
  case dutyDrain => expose_names; apply tableEntryFrame; cases kind : disposition.conclusion <;> simp [NativeDutyDrain.State.record, kind]
  case gap => apply tableEntryFrame; unfold RuleRunner.NativeState.captureGap; split <;> first | rfl | (cases ‹GapControls.Event› <;> rfl)
  case ingress => apply tableEntryFrame; cases ‹RuleRunner.Ingress› <;> rfl
  case releaseEndInput => apply tableEntryFrame; unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl

/-- An inherited stamp cannot be parked on an identifier that has not yet
been allocated: the entry has exactly the cancellation's durable clock. -/
theorem inheritedNudgeEntryHasExactOwedClock (r : Runner Original) (boot : Boots r) (n issue owed : Nat)
    (entry : NativeDutyDrain.InheritedWorkerNudge)
    (found : (r.state n).native.dutyDrain.workerNudges (issue, owed) = some entry) :
    (world (r.state n)).dispatch.obligations owed = some entry.source.clock := by
  induction n generalizing entry with
  | zero =>
    obtain ⟨_, _, _, _, _, empty⟩ := boot
    rw [empty] at found
    cases found
  | succ n prior =>
    have valid := r.valid n
    cases route : r.senderEvent n with
    | some action =>
      rw [((r.senderMoveAt n action).mp route).2.1] at found ⊢
      exact prior entry found
    | none =>
      rw [route] at valid
      have actual : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      rcases everyEntryFrame actual issue owed entry found with ⟨old, saved, same⟩ | wrote
      · rw [← same]
        exact (R9.recordedWakeRowsPersist r n (n+1) (Nat.le_succ _)).2.2 owed _ (prior old saved)
      · exact wrote

#print axioms inheritedNudgeEntryHasExactOwedClock

end Engine.V7.Contracts.Proofs.R9BSilent
