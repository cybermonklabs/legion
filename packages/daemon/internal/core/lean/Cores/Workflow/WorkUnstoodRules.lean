import Cores.Workflow.StaleEvidenceRules

/-!
# A waiting attester whose work does not stand runs its step again (INFRA-6532, #10082)

LEGION's decision of 2026-12-18 08:34Z, item (9), on the progress guarantee's exclusion `WorkNotStanding`: "no contract
left at the end: model the review handler as an engine write now, on the #10082 line, and change the rule". The engine's
review handler (`ReviewHandler.lean`) leaves a task that implements nothing waiting for its attestation at a row that no
report completed and that holds the reviewer's request for changes; a person's later review can replace that decision.
The settle skipped such a task (`row.completed == 0 && ...`) until a report stood its work, and a waiting task runs no
step, so none came. The rule: the settle rejoins an attester, its join ready, that waits for its attestation where its
work does not stand (`RejoinsWaiting`'s first case), so its attesting step runs again, as it does for a failure or a
stale join. Since LEGION's decision of 2026-12-19 02:28:59Z this holds whether or not its own work is on main (main's
`workflow/attestation.go:718`); the theorems below read it off main, as they were stated, and stay true. A task that
implements keeps waiting there, as LEGION's `81211bb4` has it; the other half of the rule, a report at any time stands
its work (`report` writes its completion as at least 1), is `Faults/WorkUnstoodWaits.lean`'s `report_stands`.

- `pass_rejoins_unstood`: one pass of the settle rejoins each such attester of its input, its join asked.
- `settle_rejoins_unstood`: the whole settle asks the join of each whose join the rerun of the done attesters, the first
  step of each pass, leaves ready (the rerun can take a need of it: `StaleEvidence.settle_waits_on_rerun_need`).
- `settle_leaves_no_unstood`: after the settle, no attester that implements nothing, its own work not on main, waits
  ready for its attestation where its work does not stand.
-/

namespace Workflow

namespace WorkUnstood

open SettleAttest SettleFrame SettleRepeat SettleFixpoint StaleEvidence

/-- One pass of the settle rejoins every attester of its input that implements nothing, whose own work is not on main,
that waits for its attestation with its join ready (`WaitsReady`) where its work does not stand (`WorkStandsDoc`), at its
first attesting place, its join asked (`AsksJoin`). -/
theorem pass_rejoins_unstood (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∃ m, (settlePass st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      implements (st.s.tasks.getD j default) = false → onMain (st.s.tasks.getD j default) = false →
      WaitsReady st.s (st.s.tasks.getD j default) → ¬ WorkStandsDoc st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      (settlePass st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default) ∧
        AsksJoin (st.s.tasks.getD j default) m := by
  obtain ⟨m, hm, hR⟩ := settle_rule st hN ha hlin
  refine ⟨m, hm, fun j hj hi hmn hw hu hok => ?_⟩
  have hA := hR j hj
  unfold AttestRule at hA
  exact hA.2.1 (Or.inr ⟨hi, hw, Or.inl hu⟩) hok

/-- A rejoined task does not wait for its attestation. -/
theorem rejoined_not_waiting {s : State} {T : Task} (h : T = Rejoined T) (hw : WaitsReady s T) : False := by
  have h2 := congrArg Task.wait h
  simp only [Rejoined] at h2
  rw [hw.2.1] at h2
  exact absurd h2 (by decide)

/-- The whole settle of the attestations asks the join of every such attester of its input whose join the rerun of the
done attesters leaves ready: its attesting step runs again. Each pass of the settle is the rerun, then `settlePass`
(`settlePassDone`, LEGION 2026-12-18 15:08Z), and the rerun can take a need of the attester (a done tester holding stale
evidence), whose join is then not ready: the pass skips it. `StaleEvidence.settle_waits_on_rerun_need` states that case:
the settle leaves the need running and waiting for its join, and the attester waiting on it. -/
theorem settle_rejoins_unstood (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∃ m, (settleAttestations st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      implements (st.s.tasks.getD j default) = false → onMain (st.s.tasks.getD j default) = false →
      WaitsReady st.s (st.s.tasks.getD j default) → ¬ WorkStandsDoc st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      JoinReady (rerunDone st).s (st.s.tasks.getD j default) →
      AsksJoin (st.s.tasks.getD j default) m := by
  obtain ⟨-, hs0, m0, hm0, -⟩ := RerunDone.rerunDone_tasks st hN (by simp [ha, hlin])
  have hN' : ((rerunDone st).s.tasks.map (·.id)).Nodup := by rw [RerunDone.rerunDone_ids]; exact hN
  have hrows : (rerunDone st).s.rows = st.s.rows := by
    have h := congrArg State.rows hs0
    exact h
  have ha' : (rerunDone st).s.attests = true := (RerunDone.rerunDone_attests st).trans ha
  have hl' : (rerunDone st).s.lingers = false := (RerunDone.rerunDone_lingers st).trans hlin
  have hlen : (rerunDone st).s.tasks.length = st.s.tasks.length := length_of_ids (RerunDone.rerunDone_ids st)
  have hT : ∀ j, (st.s.tasks.getD j default).state = TaskRunning →
      (rerunDone st).s.tasks.getD j default = st.s.tasks.getD j default := fun j hs => by
    rcases RerunDone.rerunDone_task st hN j with h | ⟨hr, -, -⟩
    · exact h
    · have := ((RerunDone.rerunsDone_iff _ _).mp hr).1
      rw [hs] at this
      exact absurd this (by decide)
  obtain ⟨m1, hm1, hR⟩ := pass_rejoins_unstood (rerunDone st) hN' ha' hl'
  have hR' : ∀ j, j < st.s.tasks.length → implements (st.s.tasks.getD j default) = false →
      onMain (st.s.tasks.getD j default) = false → WaitsReady st.s (st.s.tasks.getD j default) →
      ¬ WorkStandsDoc st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      JoinReady (rerunDone st).s (st.s.tasks.getD j default) →
      (settlePassDone st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default) ∧
        AsksJoin (st.s.tasks.getD j default) m1 := fun j hj hi hmn hw hu hok hr => by
    have hTj := hT j hw.1
    have hw' : WaitsReady (rerunDone st).s ((rerunDone st).s.tasks.getD j default) := by
      rw [hTj]; exact ⟨hw.1, hw.2.1, hr, hw.2.2.2⟩
    have hu' : ¬ WorkStandsDoc (rerunDone st).s ((rerunDone st).s.tasks.getD j default) := by
      rw [hTj]
      unfold WorkStandsDoc stepRow at hu ⊢
      rw [hrows]
      exact hu
    have h := hR j (by rw [hlen]; exact hj) (by rw [hTj]; exact hi) (by rw [hTj]; exact hmn) hw' hu'
      (by rw [hTj]; exact hok)
    rw [hTj] at h
    exact h
  obtain ⟨k, -, hS, -, hfix⟩ := settle_repeats st hN
  cases k with
  | zero =>
    refine ⟨[], by rw [hS]; simp [passes], fun j hj hi hmn hw hu hok hr => ?_⟩
    have h1 := (hR' j hj hi hmn hw hu hok hr).1
    have hfix' : settlePassDone st = st := hfix
    rw [hfix'] at h1
    exact (rejoined_not_waiting h1 hw).elim
  | succ k =>
    obtain ⟨m2, hm2⟩ := passes_effects k (settlePassDone st) (RerunDone.passDone_ids st hN)
    refine ⟨m0 ++ (m1 ++ m2), ?_, fun j hj hi hmn hw hu hok hr => ?_⟩
    · rw [hS]
      show (passes k (settlePassDone st)).effects = _
      rw [hm2]
      show (settlePass (rerunDone st)).effects ++ m2 = _
      rw [hm1, hm0, List.append_assoc, List.append_assoc]
    · obtain ⟨f, hf, hf'⟩ := (hR' j hj hi hmn hw hu hok hr).2
      exact ⟨f, List.mem_append_right _ (List.mem_append_left _ hf), hf'⟩

/-- **The rule, read on the settle's result.** After the settle of the attestations, no attester that implements
nothing, whose own work is not on main and whose line has an attesting place, waits for its attestation with its join
ready where its work does not stand: the settle's result is a fixpoint of `settlePass` (`settle_fixpoint_parts`), and
the pass would rejoin it. -/
theorem settle_leaves_no_unstood (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) (j : Nat) (hj : j < (settleAttestations st).s.tasks.length)
    (hi : implements ((settleAttestations st).s.tasks.getD j default) = false)
    (hmn : onMain ((settleAttestations st).s.tasks.getD j default) = false)
    (hw : WaitsReady (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default))
    (hok : (stepAt ((settleAttestations st).s.tasks.getD j default)
      (firstAttesting ((settleAttestations st).s.tasks.getD j default))).2 = true) :
    WorkStandsDoc (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default) :=
  Classical.byContradiction fun hu => by
    obtain ⟨k, -, hS, -, -⟩ := settle_repeats st hN
    have hNA : ((settleAttestations st).s.tasks.map (·.id)).Nodup := by rw [hS]; exact (passes_ids k st hN).1
    have hgA := passes_attests k st
    rw [← hS] at hgA
    obtain ⟨_, -, hR⟩ := pass_rejoins_unstood (settleAttestations st) hNA (hgA.1.trans ha) (hgA.2.trans hlin)
    have h1 := (hR j hj hi hmn hw hu hok).1
    rw [(settle_fixpoint_parts st hN).2] at h1
    exact rejoined_not_waiting h1 hw

/-- info: 'Workflow.WorkUnstood.pass_rejoins_unstood' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_rejoins_unstood
/-- info: 'Workflow.WorkUnstood.settle_rejoins_unstood' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_rejoins_unstood
/-- info: 'Workflow.WorkUnstood.settle_leaves_no_unstood' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_leaves_no_unstood

end WorkUnstood

end Workflow
