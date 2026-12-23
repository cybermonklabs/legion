import Engine.Proofs.R9.DrainEnable
import Engine.Proofs.R9.CutoverAttachedFrame
import Engine.Proofs.R9.AttachedBoot
import Engine.Proofs.Outbox.DrainPhase

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem finishTargetFromMove {d d' : NativeDrain.State} {f f' : TimedFleet.State}
    {p issue epoch picked old target}
    (phase : (d.ledger f issue).phase = .draining old target)
    (move : NativeDrain.Step d f p (.finishSwitch issue epoch picked) d' f') :
    picked = target := by
  cases move
  exact (OpaqueModeDrain.Phase.draining.inj (phase.symm.trans (by assumption))).2.symm

private theorem finishTarget {s t : RuleRunner.State} {p issue epoch picked old target}
    (phase : (s.native.drain.ledger s.fleet issue).phase = .draining old target)
    (actual : RuleRunner.Step Original s p (.drain (.finishSwitch issue epoch picked)) t) :
    picked = target :=
  finishTargetFromMove phase actual.drainEffect

private theorem opaqueFinishTarget {s t : OpaqueModeDrain.State} {p epoch picked old target}
    (phase : s.phase = .draining old target)
    (move : OpaqueModeDrain.Step Original.mode s p (.finishSwitch epoch picked) t) :
    picked = target := by
  cases move
  exact (OpaqueModeDrain.Phase.draining.inj (phase.symm.trans (by assumption))).2.symm

private theorem attachedFinishTarget {s t : RuleRunner.State} {p issue epoch picked old target limits}
    (phase : (s.native.drain.ledger s.fleet issue).phase = .draining old target)
    (tracked : s.modeIssue = some issue) (configured : s.native.limits = some limits)
    (actual : RuleRunner.Step Original s p (.mode (.finishSwitch epoch picked)) t) : picked = target := by
  have before := actual.attachedControlAgreesAtPhaseEdge configured tracked rfl
  have opaquePhase := before.1.symm.trans phase
  cases actual
  exact opaqueFinishTarget opaquePhase (by assumption)

/-- Recurring real compare-and-set offers service the same active drain.
The selected route can abort or finish; a finish must use the target of
that drain, not a target supplied by the fairness premise. -/
theorem coveredDrainSelectsActualConclusion (r : Runner Original) (boot : Boots r)
    (issue epoch n : Nat) (old target : Mode) (limits : Limits)
    (service : DrainConclusionService r)
    (configured : ∀ k, (r.state k).native.limits = some limits)
    (persists : (¬ ∃ k ≥ n, ∃ abort, CutoverConclusion r k issue epoch old target abort) →
      ∀ k ≥ n, ((r.state k).native.drain.ledger (timed (r.state k)) issue).phase = .draining old target)
    (recurs : (¬ ∃ k ≥ n, ∃ abort, CutoverConclusion r k issue epoch old target abort) →
      ∀ j ≥ n, ∃ k ≥ j, ∃ abort : Bool, ∃ t,
      let e := if (r.state 0).modeIssue = some issue then
        RuleRunner.Event.mode (if abort then .abortSwitch epoch else .finishSwitch epoch target)
        else RuleRunner.Event.drain (if abort then .abortSwitch issue epoch else .finishSwitch issue epoch target)
      RuleRunner.Step Original (r.state k) .dispatch e t ∧
        RuleRunner.NativeUrgency.permits Original (r.state k) e) :
    ∃ k ≥ n, ∃ abort, CutoverConclusion r k issue epoch old target abort := by
  classical
  apply Classical.byContradiction
  intro missing
  have phase := persists missing
  have eligible : ∀ j ≥ n, ∃ k ≥ j, ∃ e t,
      ((∃ picked, e = .drain (.finishSwitch issue epoch picked)) ∨ e = .drain (.abortSwitch issue epoch) ∨
        ((r.state 0).modeIssue = some issue ∧ ((∃ picked, e = .mode (.finishSwitch epoch picked)) ∨
          e = .mode (.abortSwitch epoch)))) ∧
      RuleRunner.Step (r.policy k) (r.state k) .dispatch e t ∧ RuleRunner.NativeUrgency.permits (r.policy k) (r.state k) e := by
    intro j after
    obtain ⟨k, lower, abort, t, step, legal⟩ := recurs missing j after
    have pinned : r.policy k = Original := by simp [Runner.policy]
    by_cases attached : (r.state 0).modeIssue = some issue
    · let e : RuleRunner.Event := .mode (if abort then .abortSwitch epoch else .finishSwitch epoch target)
      refine ⟨k, lower, e, t, Or.inr (Or.inr ⟨attached, ?_⟩), ?_, ?_⟩
      · cases abort
        · exact Or.inl ⟨target, rfl⟩
        · exact Or.inr rfl
      · simpa [e, attached, pinned] using step
      · simpa [e, attached, pinned] using legal
    · let e : RuleRunner.Event := .drain (if abort then .abortSwitch issue epoch else .finishSwitch issue epoch target)
      refine ⟨k, lower, e, t, ?_, ?_, ?_⟩
      · cases abort
        · exact Or.inl ⟨target, rfl⟩
        · exact Or.inr (Or.inl rfl)
      · simpa [e, attached, pinned] using step
      · simpa [e, attached, pinned] using legal
  obtain ⟨k, lower, owner, chosen⟩ := service issue epoch n eligible
  apply missing
  have pinned : r.policy k = Original := by simp [Runner.policy]
  rcases chosen with ⟨picked, finished⟩ | aborted | ⟨tracked, ⟨picked, finished⟩ | aborted⟩
  · have step := r.nativeStepAt k _ finished (by intro _ impossible; cases impossible)
    rw [pinned, owner] at step
    have same := finishTarget (phase k lower) step
    subst picked
    exact ⟨k, lower, false, R9.nativeSelectedCutoverRecords r boot k issue epoch old target false owner finished (phase k lower)⟩
  · exact ⟨k, lower, true, R9.nativeSelectedCutoverRecords r boot k issue epoch old target true owner aborted (phase k lower)⟩
  · have bound := (R9.modeAttachmentFixed r k).trans tracked
    have step := r.nativeStepAt k _ finished (by intro _ impossible; cases impossible)
    rw [pinned, owner] at step
    have same := attachedFinishTarget (phase k lower) bound (configured k) step
    subst picked
    exact ⟨k, lower, false, R9.attachedSelectedCutoverRecords r boot k issue epoch old target false owner
      bound limits (configured k) finished (phase k lower)⟩
  · have bound := (R9.modeAttachmentFixed r k).trans tracked
    exact ⟨k, lower, true, R9.attachedSelectedCutoverRecords r boot k issue epoch old target true owner
      bound limits (configured k) aborted (phase k lower)⟩


private theorem nativeFinishEpoch {d d' : NativeDrain.State} {f f' : TimedFleet.State}
    {p issue epoch target} (move : NativeDrain.Step d f p (.finishSwitch issue epoch target) d' f') :
    (d.ledger f issue).epoch = epoch := by cases move; assumption

private theorem nativeAbortEpoch {d d' : NativeDrain.State} {f f' : TimedFleet.State}
    {p issue epoch} (move : NativeDrain.Step d f p (.abortSwitch issue epoch) d' f') :
    (d.ledger f issue).epoch = epoch := by cases move; assumption

private theorem modeFinishEpoch {s t : OpaqueModeDrain.State} {p epoch target}
    (move : OpaqueModeDrain.Step Original.mode s p (.finishSwitch epoch target) t) : epoch = s.epoch := by
  cases move
  assumption

private theorem modeAbortEpoch {s t : OpaqueModeDrain.State} {p epoch}
    (move : OpaqueModeDrain.Step Original.mode s p (.abortSwitch epoch) t) : epoch = s.epoch := by
  cases move
  assumption

private theorem attachedFinishEpoch {s t : RuleRunner.State} {p issue epoch target limits}
    (configured : s.native.limits = some limits) (bound : s.modeIssue = some issue)
    (step : RuleRunner.Step Original s p (.mode (.finishSwitch epoch target)) t) :
    (s.native.drain.ledger s.fleet issue).epoch = epoch := by
  have same := (step.attachedControlAgreesAtPhaseEdge configured bound rfl).2.1
  cases step
  exact same.trans (modeFinishEpoch (by assumption)).symm

private theorem attachedAbortEpoch {s t : RuleRunner.State} {p issue epoch limits}
    (configured : s.native.limits = some limits) (bound : s.modeIssue = some issue)
    (step : RuleRunner.Step Original s p (.mode (.abortSwitch epoch)) t) :
    (s.native.drain.ledger s.fleet issue).epoch = epoch := by
  have same := (step.attachedControlAgreesAtPhaseEdge configured bound rfl).2.1
  cases step
  exact same.trans (modeAbortEpoch (by assumption)).symm

/-- A real conclusion label at the addressed drain matches its exact era
and target on both routes, and records the full compare-and-set result. -/
theorem actualDrainExitConcludes (r : Runner Original) (boot : Boots r) (m issue epoch : Nat)
    (old target : Mode) (limits : Limits) (configured : (r.state m).native.limits = some limits)
    (owner : r.owner m = .dispatch) (exit : Outbox.DrainExitLabel (r.state m) (r.event m) issue)
    (phase : ((r.state m).native.drain.ledger (timed (r.state m)) issue).phase = .draining old target)
    (generation : ((r.state m).native.drain.ledger (timed (r.state m)) issue).epoch = epoch) :
    ∃ abort, CutoverConclusion r m issue epoch old target abort := by
  have pinned : r.policy m = Original := by simp [Runner.policy]
  rcases exit with ⟨atEpoch, picked, finished⟩ | ⟨atEpoch, aborted⟩ | ⟨bound, ⟨atEpoch, picked, finished⟩ | ⟨atEpoch, aborted⟩⟩
  · have actual := r.nativeStepAt m _ finished (by intro _ impossible; cases impossible)
    rw [pinned, owner] at actual
    have sameEpoch := (nativeFinishEpoch actual.drainEffect).symm.trans generation
    have sameTarget := finishTarget phase actual
    subst atEpoch picked
    exact ⟨false, R9.nativeSelectedCutoverRecords r boot m issue epoch old target false owner finished phase⟩
  · have actual := r.nativeStepAt m _ aborted (by intro _ impossible; cases impossible)
    rw [pinned, owner] at actual
    have sameEpoch := (nativeAbortEpoch actual.drainEffect).symm.trans generation
    subst atEpoch
    exact ⟨true, R9.nativeSelectedCutoverRecords r boot m issue epoch old target true owner aborted phase⟩
  · have actual := r.nativeStepAt m _ finished (by intro _ impossible; cases impossible)
    rw [pinned, owner] at actual
    have sameEpoch := (attachedFinishEpoch configured bound actual).symm.trans generation
    have sameTarget := attachedFinishTarget phase bound configured actual
    subst atEpoch picked
    exact ⟨false, R9.attachedSelectedCutoverRecords r boot m issue epoch old target false owner
      bound limits configured finished phase⟩
  · have actual := r.nativeStepAt m _ aborted (by intro _ impossible; cases impossible)
    rw [pinned, owner] at actual
    have sameEpoch := (attachedAbortEpoch configured bound actual).symm.trans generation
    subst atEpoch
    exact ⟨true, R9.attachedSelectedCutoverRecords r boot m issue epoch old target true owner
      bound limits configured aborted phase⟩

#print axioms actualDrainExitConcludes
#print axioms coveredDrainSelectsActualConclusion

end Engine.V7.Contracts.Proofs.R9BSilent
