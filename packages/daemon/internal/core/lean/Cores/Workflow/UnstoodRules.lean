import Cores.Workflow.SettleFixpoint

/-!
# A waiting task whose work does not stand is settled (INFRA-6532, t-g1-rhb)

The classification's row "Review handler: HANDOFF_HEAD_REQUIRED, the unstood rejoin, completion time max(t, 1)": a task
waits for its attestation, its join ready, at a step whose row is not completed and holds no reviewer's own approval
(`WorkStandsDoc` false). A waiting task runs no step, so no report will stand that work, and #10082's settle skipped
such a task. The engine's review handler leaves it so: its reviewer's own approval ends the review round before the
reviewer reports, the task waits at its merge's gate, and a person's later approval at the same head is written over the
row (ClassifyUnstood, `origin/infra-6532/classify-unstood-implementing` 2573b1d3). LEGION's rule (Envoy 2026-12-19
20:38:36Z, as he read it at 2026-12-20 02:06:49Z): the settle's pass rejoins such a task that implements nothing
(cb2c4582's rejoin); a task that implements goes on only at a review, and where no approval of its pull request's head
decides it, its review is entered again: its reviewer starts again at the same head, no pass is counted, its implementer
is untouched, and a person's approval held there decides the reviewer's next report (`keepHeldApproval`). A task whose
own pull request merged moves on at its review by the merged-task rule (LEGION 2026-12-17 22:52Z), the merge being the
outcome. At any other step a task that implements and whose work does not stand waits on: it is moved past no step that
has not reported (`Progress.Close.WorkNotStanding`).

- `keepHeldApproval_unreported` (t-g1-pm's case, unchanged) and `keepHeldApproval_awaitsReport` (this rule's case): a
  person's approval waiting for its reviewer's report is put back on the entered row, on a row whose completion a
  rejoin kept and on a row with no report at all; `keepHeldApproval_drops`: any other decision is left as the entry left
  it, so the reviewer's own approval with no completion is not kept (`keepHeldApproval_own`).
- `pass_rejoins_unstood`: one pass of the settle rejoins each attester that implements nothing whose work does not
  stand, its join asked.
- `pass_reenters_unstood`: one pass enters again the review of each task that implements, waits ready for its
  attestation at a review, and whose review does not let it through (`ReviewLets`), whatever its row's completion.
- `settle_leaves_no_unstood`: after the settle no task that implements nothing waits ready where its work does not
  stand, and no task that implements waits ready at a review that does not let it through.
-/

namespace Workflow

namespace UnstoodRules

open SettleAttest SettleFixpoint SettleRepeat

/-! ## The approval the re-entry keeps -/

/-- `rows`, the row of `held`'s key holding `held`'s decision again. -/
def withHeld (held : Row) (rows : List Row) : List Row :=
  rows.map fun row => if row.task == held.task && row.place == held.place && row.role == held.role
    then { row with decision := held.decision } else row

/-- t-g1-pm's case: a person's approval on an `unreported` row, its completion the one a rejoin kept, is put back. -/
theorem keepHeldApproval_unreported {held : Row} (rows : List Row) (hu : unreported held = true)
    (ha : held.decision.state = DecisionApproved) : keepHeldApproval held rows = withHeld held rows := by
  unfold keepHeldApproval withHeld
  simp [hu, ha]

/-- This rule's case: a person's approval on a reviewer's row with no completion and no report (`awaitsReport`) is put
back, so it decides the report of the review entered again. -/
theorem keepHeldApproval_awaitsReport {held : Row} (rows : List Row) (hw : awaitsReport held = true)
    (ha : held.decision.state = DecisionApproved) : keepHeldApproval held rows = withHeld held rows := by
  unfold keepHeldApproval withHeld
  simp [hw, ha]

/-- Every other decision is left as the entry left it. -/
theorem keepHeldApproval_drops {held : Row} (rows : List Row) (hu : unreported held = false)
    (hw : awaitsReport held = false) : keepHeldApproval held rows = rows := by
  unfold keepHeldApproval
  simp [hu, hw]

/-- The reviewer's own approval on a row with no completion is not kept: an approval ends at a push (R13), and a
review entered again decides again. -/
theorem keepHeldApproval_own {held : Row} (rows : List Row) (hc : held.completed = 0)
    (hp : held.decision.person = false) : keepHeldApproval held rows = rows := by
  refine keepHeldApproval_drops rows ?_ ?_
  · unfold unreported
    simp [hc]
  · unfold awaitsReport
    simp [hp]

/-- A row `awaitsReport` holds is a row whose work does not stand: no completion, a person's decision. -/
theorem awaitsReport_unstood {row : Row} (h : awaitsReport row = true) :
    row.completed = 0 ∧ row.decision.person = true := by
  unfold awaitsReport at h
  simp only [Bool.and_eq_true, beq_iff_eq] at h
  exact ⟨h.1.1.1.2, h.2⟩

/-! ## One pass -/

/-- **One pass of the settle rejoins each attester that implements nothing and waits ready where its work does not
stand**, at its first attesting place, its join asked. -/
theorem pass_rejoins_unstood (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∃ m, (settlePass st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      implements (st.s.tasks.getD j default) = false →
      WaitsReady st.s (st.s.tasks.getD j default) → ¬ WorkStandsDoc st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      (settlePass st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default) ∧
        AsksJoin (st.s.tasks.getD j default) m := by
  obtain ⟨m, hm, hR⟩ := settle_rule st hN ha hlin
  refine ⟨m, hm, fun j hj hi hw hu hok => ?_⟩
  have hA := hR j hj
  unfold AttestRule at hA
  exact hA.2.1 (Or.inr ⟨hi, hw, Or.inl hu⟩) hok

/-- A task that implements and waits ready for its attestation, whose review does not let it through, is in the case
of a review entered again, whatever its row's completion: no rejoin takes a task that implements, and a review that
does not let a task through is a review. -/
theorem reenters_of_implements {s : State} {T : Task} (hi : implements T = true) (hw : WaitsReady s T)
    (hl : ¬ ReviewLets s T) : ReentersReview s T :=
  ⟨⟨hw.1, hw.2.1, hw.2.2.1, hw.2.2.2, Or.inr ⟨hi, Decidable.byContradiction fun hp => hl fun hp' => absurd hp' hp⟩⟩,
    fun ⟨h, _⟩ => by rw [hi] at h; exact absurd h (by decide), hl⟩

/-- **One pass of the settle enters again the review of each task that implements, waits ready for its attestation,
and whose review does not let it through** (`ReviewLets`: no approval of its pull request's head decides it), whether
or not its work stands: the review entered again (`ReenteredAt`: its wait ended, not moved back and carrying nothing),
at its place, waiting for its attestation no more. -/
theorem pass_reenters_unstood (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) (j : Nat) (hj : j < st.s.tasks.length)
    (hi : implements (st.s.tasks.getD j default) = true) (hw : WaitsReady st.s (st.s.tasks.getD j default))
    (hl : ¬ ReviewLets st.s (st.s.tasks.getD j default)) :
    ReenteredAt st j ((settlePass st).s.tasks.getD j default) (settlePass st).effects ∧
      ((settlePass st).s.tasks.getD j default).wait ≠ WaitAttestation ∧
      ((settlePass st).s.tasks.getD j default).«at» = (st.s.tasks.getD j default).«at» :=
  reenters_after_pass st hN ha hlin j hj (reenters_of_implements hi hw hl)

/-! ## The whole settle -/

/-- A rejoined task does not wait for its attestation. -/
theorem rejoined_not_waiting {s : State} {T : Task} (h : T = Rejoined T) (hw : WaitsReady s T) : False := by
  have h2 := congrArg Task.wait h
  simp only [Rejoined] at h2
  rw [hw.2.1] at h2
  exact absurd h2 (by decide)

/-- **The rule, read on the settle's result.** After the settle of the attestations, a task that implements nothing and
waits ready for its attestation, its line holding an attesting place, stands on its work; and a task that implements and
waits ready for its attestation is let through by its review: the settle's result is a fixpoint of its pass
(`settle_fixpoint`), and the pass would rejoin the first or enter the review of the second again. -/
theorem settle_leaves_no_unstood (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) (j : Nat) (hj : j < (settleAttestations st).s.tasks.length)
    (hw : WaitsReady (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default)) :
    (implements ((settleAttestations st).s.tasks.getD j default) = false →
      (stepAt ((settleAttestations st).s.tasks.getD j default)
        (firstAttesting ((settleAttestations st).s.tasks.getD j default))).2 = true →
      WorkStandsDoc (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default)) ∧
    (implements ((settleAttestations st).s.tasks.getD j default) = true →
      ReviewLets (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default)) := by
  obtain ⟨k, -, hS, -, -⟩ := settle_repeats st hN
  have hNA : ((settleAttestations st).s.tasks.map (·.id)).Nodup := by rw [hS]; exact (passes_ids k st hN).1
  have hgA := passes_attests k st
  rw [← hS] at hgA
  have haA : (settleAttestations st).s.attests = true := hgA.1.trans ha
  have hlA : (settleAttestations st).s.lingers = false := hgA.2.trans hlin
  have hfix := settle_fixpoint st hN
  refine ⟨fun hi hok => Classical.byContradiction fun hu => ?_, fun hi => Classical.byContradiction fun hl => ?_⟩
  · obtain ⟨_, -, hR⟩ := pass_rejoins_unstood (settleAttestations st) hNA haA hlA
    have h1 := (hR j hj hi hw hu hok).1
    rw [hfix] at h1
    exact rejoined_not_waiting h1 hw
  · have h1 := (pass_reenters_unstood (settleAttestations st) hNA haA hlA j hj hi hw hl).2.1
    rw [hfix] at h1
    exact h1 hw.2.1

/--
info: 'Workflow.UnstoodRules.keepHeldApproval_unreported' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms keepHeldApproval_unreported
/--
info: 'Workflow.UnstoodRules.keepHeldApproval_awaitsReport' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms keepHeldApproval_awaitsReport
/-- info: 'Workflow.UnstoodRules.keepHeldApproval_drops' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms keepHeldApproval_drops
/-- info: 'Workflow.UnstoodRules.keepHeldApproval_own' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms keepHeldApproval_own
/-- info: 'Workflow.UnstoodRules.awaitsReport_unstood' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms awaitsReport_unstood
/-- info: 'Workflow.UnstoodRules.pass_rejoins_unstood' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_rejoins_unstood
/-- info: 'Workflow.UnstoodRules.pass_reenters_unstood' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_reenters_unstood
/-- info: 'Workflow.UnstoodRules.settle_leaves_no_unstood' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_leaves_no_unstood

end UnstoodRules

end Workflow
