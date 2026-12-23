import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem afterDutyDrainKeepsOtherWorkerNudge (s : RuleRunner.State) (writer issue owed epoch : Nat)
    (phase : OpaqueModeDrain.Phase) (action : Option (Option Mode)) (other : issue ≠ writer) :
    (Original.afterDutyDrain s writer phase epoch action).workerNudges (issue, owed) =
      s.native.dutyDrain.workerNudges (issue, owed) := by
  unfold RuleRunner.Rules.afterDutyDrain
  split
  · rfl
  · cases phase with
    | active old => cases old <;> cases action <;> first | rfl | (rename_i a; cases a <;> rfl)
    | draining old target => cases action <;> first
      | rfl
      | (rename_i a; cases a <;> simp [NativeDutyDrain.State.installWorkerNudges, other])

private theorem afterDutyDrainKeepsActiveWorkerNudge (s : RuleRunner.State) (issue owed epoch : Nat)
    (old : Mode) (action : Option (Option Mode)) :
    (Original.afterDutyDrain s issue (.active old) epoch action).workerNudges (issue, owed) =
      s.native.dutyDrain.workerNudges (issue, owed) := by
  unfold RuleRunner.Rules.afterDutyDrain
  split
  · rfl
  · cases old <;> cases action <;> first | rfl | (rename_i a; cases a <;> rfl)

private theorem lowerDrainGuard {d d' : NativeDrain.State} {f g : TimedFleet.State} {p issue attempt source successor}
    (move : NativeDrain.Step d f p (.cancelWorkerReservation issue attempt source successor) d' g) :
    NativeDrain.InDrain d f issue := by
  cases move
  exact ‹d.workerCancellationEnabled f issue attempt source successor›.1

private theorem nativeWorkerNudgeFrame {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p (.drain e) t)
    (query owed : Nat) (old : Mode) (active : (s.native.drain.ledger s.fleet query).phase = .active old) :
    t.native.dutyDrain.workerNudges (query, owed) = s.native.dutyDrain.workerNudges (query, owed) := by
  cases step
  expose_names
  have core : ∀ action, (Original.afterDutyDrain s issue
      (s.native.drain.ledger s.fleet issue).phase (s.native.drain.ledger s.fleet issue).epoch action).workerNudges
        (query, owed) = s.native.dutyDrain.workerNudges (query, owed) := by
    intro action
    by_cases same : query = issue
    · subst query
      rw [active]
      exact afterDutyDrainKeepsActiveWorkerNudge _ _ _ _ _ _
    · exact afterDutyDrainKeepsOtherWorkerNudge _ _ _ _ _ _ _ same
  cases e <;> try rfl
  case fence | finishSwitch | abortSwitch => exact core _
  case transfer =>
    cases move
    cases identified
    simp [RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit] <;> split <;> rfl
  case cancelWorkerReservation owner attempt source successor =>
    cases identified
    obtain ⟨_, previous, target, draining⟩ := lowerDrainGuard move
    have other : query ≠ issue := by
      intro same
      subst query
      cases (active.symm.trans draining)
    change (Original.afterNativeDutyDrain s issue _ (.cancelWorkerReservation issue attempt source successor)).workerNudges
      (query, owed) = s.native.dutyDrain.workerNudges (query, owed)
    cases successor with
    | none => rfl
    | some fresh =>
      simp only [RuleRunner.Rules.afterNativeDutyDrain]
      split
      · rfl
      · cases noted : source.nudge with
        | none => simp [NativeDutyDrain.State.seedWorkerNudge, NativeDutyDrain.State.inherit, noted]
        | some stamp => simp [NativeDutyDrain.State.seedWorkerNudge, NativeDutyDrain.State.inherit, noted, put, other]

private theorem attachedWorkerNudgeFrame {s t : RuleRunner.State} {p e limits}
    (step : RuleRunner.Step Original s p (.mode e) t) (configured : s.native.limits = some limits)
    (query owed : Nat) (old : Mode) (active : (s.native.drain.ledger s.fleet query).phase = .active old) :
    t.native.dutyDrain.workerNudges (query, owed) = s.native.dutyDrain.workerNudges (query, owed) := by
  have coherent : NativeDrain.mirrorsControl e = true → s.modeIssue = some query →
      s.mode.phase = .active old := fun mirrors bound =>
    (step.attachedControlAgreesAtPhaseEdge configured bound mirrors).1.symm.trans active
  cases step
  expose_names
  cases e <;> try rfl
  all_goals
    by_cases same : query = issue
    · subst query
      have phase := coherent rfl bound
      simp [RuleRunner.Rules.afterAttachedDutyDrain, phase] <;> exact afterDutyDrainKeepsActiveWorkerNudge _ _ _ _ _ _
    · exact afterDutyDrainKeepsOtherWorkerNudge _ _ _ _ _ _ _ same

private theorem composedWorkerNudgeFrame {s t : RuleRunner.State} {p e limits}
    (step : RuleRunner.Step Original s p e t) (configured : s.native.limits = some limits)
    (issue owed : Nat) (old : Mode) (active : (s.native.drain.ledger s.fleet issue).phase = .active old) :
    t.native.dutyDrain.workerNudges (issue, owed) = s.native.dutyDrain.workerNudges (issue, owed) := by
  by_cases native : ∃ event, e = .drain event
  · obtain ⟨event, rfl⟩ := native
    exact nativeWorkerNudgeFrame step issue owed old active
  by_cases attached : ∃ event, e = .mode event
  · obtain ⟨event, rfl⟩ := attached
    exact attachedWorkerNudgeFrame step configured issue owed old active
  cases step <;> try rfl
  case drain => exact (native ⟨_, rfl⟩).elim
  case mode => exact (attached ⟨_, rfl⟩).elim
  case dutyDrain => expose_names; cases kind : disposition.conclusion <;> simp [NativeDutyDrain.State.record, kind]
  case gap => unfold RuleRunner.NativeState.captureGap; split <;> first | rfl | (cases ‹GapControls.Event› <;> rfl)
  case ingress => cases ‹RuleRunner.Ingress› <;> rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl

/-- Active authority preserves the installed worker entry even when other
issues undergo cutover. The actual nudge application only writes the daemon clock. -/
theorem activeWindowKeepsInheritedNudge (r : Runner Original) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits)
    (n m issue id : Nat) (old : Mode) (later : n ≤ m)
    (active : ∀ k, n ≤ k → k < m → ((r.state k).native.drain.ledger (timed (r.state k)) issue).phase = .active old) :
    (r.state m).native.dutyDrain.workerNudges (issue, id) = (r.state n).native.dutyDrain.workerNudges (issue, id) := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => rfl
  | succ k prior =>
    have prev := prior (fun j lower upper => active j lower (by omega))
    change (r.state (n+k+1)).native.dutyDrain.workerNudges (issue, id) = _
    cases sender : r.senderEvent (n+k) with
    | some action => rwa [((r.senderMoveAt (n+k) action).mp sender).2.1]
    | none =>
      have valid := r.valid (n+k)
      rw [sender] at valid
      have step : RuleRunner.Step Original (r.state (n+k)) (r.owner (n+k)) (r.event (n+k)) (r.state (n+k+1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      exact (composedWorkerNudgeFrame step (config _) issue id old (active _ (by omega) (by omega))).trans prev

#print axioms activeWindowKeepsInheritedNudge

end Engine.V7.Contracts.Proofs.R9BSilent
