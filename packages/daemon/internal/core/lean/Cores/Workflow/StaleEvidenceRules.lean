import Cores.Workflow.SettleAttest
import Cores.Workflow.SettleFixpoint

/-!
# Stale attestation evidence reruns the attester (INFRA-6532, #10082)

LEGION's decision of 2026-12-18 07:39Z (INFRA-3570), model first, which replaced its 06:36Z rule on ProgressProof's
route to a two-task stall (`Faults/StaleEvidenceStalls.lean` ports it): the settle rejoins an attester whose own
evidence for any input it reads, on main or not, is not a current pass at that input's current passed head, or is stale
(missing, or of another source head), so its attesting step runs again: the stale-evidence rerun R13 allows, not a new
step. Coverage (`attesterCovered`, `taskAttested`) is as it was: a task is done only when each step that attests it gave
it a current pass (R7). For an input on main, R7 closes the loop: a failure whose named tasks are all on main is refused
and the step passes ("the failure is main's"), so the rerun ends in a pass of that input.

The copy reads the rule as one predicate, `ownEvidenceStale`, in the two rejoins of the settle's pass (`settlePass`),
which the settle repeats until a pass changes nothing (`settleAttestations`, LEGION 2026-12-18 01:41Z).

- `ownEvidenceStale_iff`: the predicate is the rule's words (`HoldsStaleEvidence`).
- `pass_rejoins_stale`: one pass rejoins an attester that implements nothing, whose own work is not on main, whose
  join is ready, that passed or waits for its attestation where its work stands, and that holds stale own evidence for
  an input it reads, its join asked.
- `settle_rejoins_stale` (i): the whole settle asks the join of every such attester of its input.
  `settle_leaves_no_stale` (i): the settle's result holds no such attester: every attester it leaves passed, or
  waiting for its attestation where its work stands, with its join ready, holds no stale own evidence. It reads the
  settle's fixpoint (`SettleFixpoint.settle_fixpoint`), so it is stronger than a statement of one pass.
- `stale_once` (ii), the half that is about the predicate: a current pass of an input at its current passed head is no
  stale row, and stays none while that row and that head stand. The route shows the other half on the copy: the
  rerun's pass is a current pass, and no second rerun follows (`Faults/StaleEvidenceStalls.lean`, `route_open` and
  `route_finished`).
-/

namespace Workflow

namespace StaleEvidence

open SettleAttest SettleFrame DoneOnly SettleRepeat SettleFixpoint

/-! ## The rule's words -/

/-- `t`'s own evidence for the input `id` at the place `p` is missing, of another source head than `id`'s current
passed head, or not a pass. -/
def StaleRow (s : State) (t : Task) (p : Int64) (id : String) : Prop :=
  (evidenceOf s.evidence id t.id p).2 = false ∨
    (evidenceOf s.evidence id t.id p).1.sourceHead ≠ (taskOf s.tasks id).1.passedHead ∨
    (evidenceOf s.evidence id t.id p).1.verdict ≠ VerdictPass

/-- At an attesting place of `t`'s line, `t`'s own evidence for an input its step there reads is stale. -/
def HoldsStaleEvidence (s : State) (t : Task) : Prop :=
  ∃ k < t.line.length, isStepPlace t (Int64.ofNat (k + 1)) = true ∧
    ∃ id ∈ attestedInputs s t (Int64.ofNat (k + 1)), StaleRow s t (Int64.ofNat (k + 1)) id

/-- `t`'s own evidence for `id` at `p` is a pass at `id`'s current passed head. -/
def CurrentPass (s : State) (t : Task) (p : Int64) (id : String) : Prop :=
  (evidenceOf s.evidence id t.id p).2 = true ∧
    (evidenceOf s.evidence id t.id p).1.sourceHead = (taskOf s.tasks id).1.passedHead ∧
    (evidenceOf s.evidence id t.id p).1.verdict = VerdictPass

theorem staleAt_iff (s : State) (t : Task) (p : Int64) (id : String) :
    ownEvidenceStaleAt s t p id = true ↔ StaleRow s t p id := by
  unfold ownEvidenceStaleAt StaleRow
  cases (evidenceOf s.evidence id t.id p).2 <;> simp [bne_iff_ne]

/-- The copy's predicate is the rule's words. -/
theorem ownEvidenceStale_iff (s : State) (t : Task) : ownEvidenceStale s t = true ↔ HoldsStaleEvidence s t := by
  unfold ownEvidenceStale HoldsStaleEvidence
  simp only [List.any_eq_true, List.mem_range, Bool.and_eq_true, staleAt_iff]

/-! ## (i) -/

/-- One pass of the settle rejoins every attester that implements nothing, whose own work is not on main, whose join is
ready, that passed, is done (LEGION 2026-12-18 08:34Z), or waits for its attestation where its work stands
(`WaitsSettled`), and that holds stale own evidence for an input it reads (`HoldsStaleEvidence`), at its first attesting
place, its join asked (`AsksJoin`). -/
theorem pass_rejoins_stale (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∃ m, (settlePass st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      implements (st.s.tasks.getD j default) = false → onMain (st.s.tasks.getD j default) = false →
      JoinReady st.s (st.s.tasks.getD j default) →
      ((st.s.tasks.getD j default).state = TaskPassed ∨ (st.s.tasks.getD j default).state = TaskDone ∨
        WaitsSettled st.s (st.s.tasks.getD j default)) →
      HoldsStaleEvidence st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      (settlePass st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default) ∧
        AsksJoin (st.s.tasks.getD j default) m := by
  obtain ⟨m, hm, hR⟩ := settle_rule st hN ha hlin
  refine ⟨m, hm, fun j hj hi hmn hjr hs hst hok => ?_⟩
  have hst' := (ownEvidenceStale_iff _ _).mpr hst
  have hA := hR j hj
  unfold AttestRule at hA
  refine hA.2.1 ?_ hok
  rcases hs with hp | hd | hw
  · exact Or.inl ⟨hi, hmn, hjr, Or.inr ⟨Or.inl hp, hst'⟩, Or.inl hp⟩
  · exact Or.inl ⟨hi, hmn, hjr, Or.inr ⟨Or.inr hd, hst'⟩, Or.inr (Or.inr ⟨hd, hst'⟩)⟩
  · exact Or.inr ⟨hi, hmn, hw.ready, Or.inr (Or.inr (Or.inr hst'))⟩

/-- A rejoined task is neither passed, nor done, nor waiting for its attestation where its work stands. -/
theorem rejoined_not_settled {s : State} {T : Task} (h : T = Rejoined T)
    (hs : T.state = TaskPassed ∨ T.state = TaskDone ∨ WaitsSettled s T) : False := by
  rcases hs with hp | hd | hw
  · have h2 := congrArg Task.state h
    simp only [Rejoined] at h2
    rw [hp] at h2
    exact absurd h2 (by decide)
  · have h2 := congrArg Task.state h
    simp only [Rejoined] at h2
    rw [hd] at h2
    exact absurd h2 (by decide)
  · have h2 := congrArg Task.wait h
    simp only [Rejoined] at h2
    rw [hw.2.1] at h2
    exact absurd h2 (by decide)

/-- The passes only add effects. -/
theorem passes_effects : ∀ (k : Nat) (x : Stepping), (x.s.tasks.map (·.id)).Nodup →
    ∃ m, (passes k x).effects = x.effects ++ m
  | 0, x, _ => ⟨[], by simp [passes]⟩
  | k + 1, x, h => by
    obtain ⟨-, -, -, hid, m1, hm1, -⟩ := pass_moves_frame x h
    have h' : ((settlePass x).s.tasks.map (·.id)).Nodup := by rw [hid]; exact h
    obtain ⟨m2, hm2⟩ := passes_effects k (settlePass x) h'
    refine ⟨m1 ++ m2, ?_⟩
    show (passes k (settlePass x)).effects = _
    rw [hm2, hm1, List.append_assoc]

/-- **(i)** The whole settle of the attestations asks the join of every attester of its input that implements nothing,
whose own work is not on main, whose join is ready, that passed, is done, or waits for its attestation where its work
stands, and that holds stale own evidence for an input it reads: its attesting step runs again. -/
theorem settle_rejoins_stale (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∃ m, (settleAttestations st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      implements (st.s.tasks.getD j default) = false → onMain (st.s.tasks.getD j default) = false →
      JoinReady st.s (st.s.tasks.getD j default) →
      ((st.s.tasks.getD j default).state = TaskPassed ∨ (st.s.tasks.getD j default).state = TaskDone ∨
        WaitsSettled st.s (st.s.tasks.getD j default)) →
      HoldsStaleEvidence st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      AsksJoin (st.s.tasks.getD j default) m := by
  obtain ⟨m1, hm1, hR⟩ := pass_rejoins_stale st hN ha hlin
  obtain ⟨k, -, hS, -, hfix⟩ := settle_repeats st hN
  cases k with
  | zero =>
    refine ⟨[], by rw [hS]; simp [passes], fun j hj hi hmn hjr hs hst hok => ?_⟩
    have h1 := (hR j hj hi hmn hjr hs hst hok).1
    have hfix' : settlePass st = st := hfix
    rw [hfix'] at h1
    exact (rejoined_not_settled h1 hs).elim
  | succ k =>
    obtain ⟨-, -, -, hid, -, -, -⟩ := pass_moves_frame st hN
    have h' : ((settlePass st).s.tasks.map (·.id)).Nodup := by rw [hid]; exact hN
    obtain ⟨m2, hm2⟩ := passes_effects k (settlePass st) h'
    refine ⟨m1 ++ m2, ?_, fun j hj hi hmn hjr hs hst hok => ?_⟩
    · rw [hS]
      show (passes k (settlePass st)).effects = _
      rw [hm2, hm1, List.append_assoc]
    · obtain ⟨f, hf, hf'⟩ := (hR j hj hi hmn hjr hs hst hok).2
      exact ⟨f, List.mem_append_left _ hf, hf'⟩

/-- **(i)** After the settle of the attestations no attester that implements nothing, whose own work is not on main,
whose join is ready, and that passed, is done, or waits for its attestation where its work stands holds stale own
evidence for an input it reads: the settle's result is a fixpoint of its pass (`settle_fixpoint`), and the pass would
rejoin it. -/
theorem settle_leaves_no_stale (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) (j : Nat) (hj : j < (settleAttestations st).s.tasks.length)
    (hi : implements ((settleAttestations st).s.tasks.getD j default) = false)
    (hmn : onMain ((settleAttestations st).s.tasks.getD j default) = false)
    (hjr : JoinReady (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default))
    (hs : ((settleAttestations st).s.tasks.getD j default).state = TaskPassed ∨
      ((settleAttestations st).s.tasks.getD j default).state = TaskDone ∨
      WaitsSettled (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default))
    (hok : (stepAt ((settleAttestations st).s.tasks.getD j default)
      (firstAttesting ((settleAttestations st).s.tasks.getD j default))).2 = true) :
    ¬ HoldsStaleEvidence (settleAttestations st).s ((settleAttestations st).s.tasks.getD j default) := fun hst => by
  obtain ⟨k, -, hS, -, -⟩ := settle_repeats st hN
  have hNA : ((settleAttestations st).s.tasks.map (·.id)).Nodup := by rw [hS]; exact (passes_ids k st hN).1
  have hgA := passes_attests k st
  rw [← hS] at hgA
  obtain ⟨_, -, hR⟩ := pass_rejoins_stale (settleAttestations st) hNA (hgA.1.trans ha) (hgA.2.trans hlin)
  have h1 := (hR j hj hi hmn hjr hs hst hok).1
  rw [settle_fixpoint st hN] at h1
  exact rejoined_not_settled h1 hs

/-! ## (ii), the half about the predicate -/

/-- **(ii)** A current pass of an input at its current passed head is no stale row, in every state that keeps that row
and that head: the predicate turns true there again only through a new passed head of the input or a new row of the
attester, so the rerun the settle asks for it happens once per input per passed head. -/
theorem stale_once {s : State} {t : Task} {p : Int64} {id : String} (h : CurrentPass s t p id) :
    ∀ s' : State, evidenceOf s'.evidence id t.id p = evidenceOf s.evidence id t.id p →
      (taskOf s'.tasks id).1.passedHead = (taskOf s.tasks id).1.passedHead →
      ownEvidenceStaleAt s' t p id = false := by
  intro s' he hp
  obtain ⟨h1, h2, h3⟩ := h
  unfold ownEvidenceStaleAt
  rw [he, hp, h1, h2, h3]
  simp

/-- info: 'Workflow.StaleEvidence.ownEvidenceStale_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ownEvidenceStale_iff
/-- info: 'Workflow.StaleEvidence.pass_rejoins_stale' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_rejoins_stale
/-- info: 'Workflow.StaleEvidence.settle_rejoins_stale' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_rejoins_stale
/-- info: 'Workflow.StaleEvidence.settle_leaves_no_stale' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_leaves_no_stale
/-- info: 'Workflow.StaleEvidence.stale_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stale_once

end StaleEvidence

end Workflow
