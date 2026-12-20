import Cores.Workflow.C5
import Cores.Workflow.Proofs
import Cores.Workflow.CaseRules
import Cores.Workflow.ProofsReturn

/-!
# The sign-off pass run to rest ends (INFRA-6532 S4)

Go's `settleSignOffsToRest` (`core/workflow/settle.go`, 812d36f2) loops with no bound: the owner's sign-off pass, and
while it moves a task on a plan that attests, the whole attestation settle and the pass again. The copy's
`settleSignOffsToRest` (Step.lean) runs at most the steps of all the lines plus one rounds (`signOffRounds`). This
module proves that bound is never reached, at every stepping whose tasks' ids are distinct, so the copy is Go's loop:

- `left` is what is left to move of a task: where it runs, does not wait for its join, and stands at a step of its
  line, the acceptances of its line after that step, plus one where it stands at an acceptance waiting for nothing;
  else nothing. `measure` sums it over the tasks. A task stands at most its line's length (`left_le`).
- The pass lowers the measure by one at least where it moves a task (`measure_pass`): it moves a task signed off,
  which stands at an acceptance waiting for nothing, and the task it leaves waits for its attestation at that place,
  stands at the next place, or is finished (`moved_left`).
- The attestation settle never raises it (`measure_settle`): a rejoin leaves its task waiting for its join, which
  counts nothing; a move leaves its task as `moved_left` says, from a task waiting for its attestation, which counts
  no acceptance at its place; the finish makes passed tasks done; no write touches another task but to make a passed
  task done.
- So past the measure more rounds change nothing (`rounds_stable`), and the bound is past the measure (`rested`).

The premise, distinct task ids, is the workflow State's input contract (`C5Frames.DistinctTasks`: `plan.FromBlocks`
refuses one id on two task blocks, `packages/daemon/internal/plan/blocks.go`, and `plan_tasks` is keyed by
`(issue, generation, task)`; the ledger's WF-1/PG-C1), which every step keeps (`DoneKept.step_nodup`). At a `Settle`
the rest loop runs on the attestation settle's output, which keeps the input's ids (`SettleFrame.settled_settle`); at
the sign-off event on the input with the acceptance's row written, which writes no task. `SettlePasses.settle_passes`
and `SignOffEvent.signOff_applied` take it as `hN`.
-/

namespace Workflow.SignOffRestEnds

open SettleFrame

/-- The index in its line of the step a task stands at (`stepAt`'s). -/
def stepIndex (t : Task) : Nat := (t.«at» - 1).toNatClampNeg

/-- Whether a step of a line is the owner's acceptance. -/
def accepts (l : LineStep) : Bool := l.phase == Accepting

/-- The acceptances of a task's line after the step it stands at. -/
def acceptancesAfter (t : Task) : Nat := ((t.line.drop (stepIndex t + 1)).filter accepts).length

/-- A task the rest loop can still move: it runs, does not wait for its join, and stands at a step of its line. -/
def live (t : Task) : Bool := t.state == TaskRunning && t.wait != WaitJoin && (stepAt t t.«at»).2

/-- What is left to move of a task: the acceptances after its step, plus one where it stands at an acceptance waiting
for nothing, where it is `live`; else nothing. -/
def left (t : Task) : Nat :=
  if live t then acceptancesAfter t + (if accepts (stepAt t t.«at»).1 && t.wait == "" then 1 else 0) else 0

/-- What is left to move of a stepping's tasks. -/
def measure (st : Stepping) : Nat := (st.s.tasks.map left).sum

/-! ## Places -/

/-- A task at a step stands at a place from one to its line's length, and the step is its line's at that index. -/
theorem stepAt_ok {t : Task} {p : Int64} (h : (stepAt t p).2 = true) :
    1 ≤ p ∧ p ≤ Int64.ofNat t.line.length ∧ (stepAt t p).1 = t.line.getD (p - 1).toNatClampNeg default := by
  unfold stepAt at h ⊢
  split at h
  · exact absurd h (by decide)
  · rename_i hc
    rw [if_neg hc]
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, gt_iff_lt] at hc
    obtain ⟨h1, h2⟩ := hc
    rw [Int64.lt_iff_toInt_lt] at h1 h2
    refine ⟨?_, ?_, rfl⟩
    · rw [Int64.le_iff_toInt_le]; omega
    · rw [Int64.le_iff_toInt_le]; omega

/-- The place after a place at least one, itself at least one, has the next index. -/
theorem index_succ {p : Int64} (h1 : 1 ≤ p) (h2 : 1 ≤ p + 1) :
    (p + 1 - 1).toNatClampNeg = (p - 1).toNatClampNeg + 1 := by
  rw [Int64.add_sub_cancel]
  rw [Int64.le_iff_toInt_le] at h1
  have hmax := Int64.toInt_le p
  have hm : Int64.maxValue.toInt = 2 ^ 63 - 1 := by decide
  have h1' : (1 : Int64).toInt = 1 := by decide
  rw [h1'] at h1
  have e1 : (p - 1).toInt = p.toInt - 1 := by
    rw [Int64.toInt_sub, h1']
    apply Int.bmod_eq_of_le <;> omega
  rw [← Int64.toNat_toInt, ← Int64.toNat_toInt, e1]
  have a1 := Int.toNat_of_nonneg (show 0 ≤ p.toInt by omega)
  have a2 := Int.toNat_of_nonneg (show 0 ≤ p.toInt - 1 by omega)
  omega

/-- The acceptances after an index are the one at the next index, where it is one, and those after it. -/
theorem acceptances_split (l : List LineStep) (k : Nat) (hk : k < l.length) :
    ((l.drop k).filter accepts).length =
      (if accepts (l.getD k default) then 1 else 0) + ((l.drop (k + 1)).filter accepts).length := by
  rw [List.drop_eq_getElem_cons hk, List.filter_cons]
  have hg : l.getD k default = l[k] := by
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some]
  rw [hg]
  split <;> simp <;> omega

/-! ## What is left of one task -/

theorem left_of_state {t : Task} (h : t.state ≠ TaskRunning) : left t = 0 := by
  unfold left live
  have : (t.state == TaskRunning) = false := by simpa using h
  simp [this]

theorem left_of_wait {t : Task} (h : t.wait = WaitJoin) : left t = 0 := by
  unfold left live
  simp [h]

/-- A task stands at most its line's length. -/
theorem left_le (t : Task) : left t ≤ t.line.length := by
  unfold left
  split
  · rename_i hl
    have hok : (stepAt t t.«at»).2 = true := by
      unfold live at hl
      simp only [Bool.and_eq_true] at hl
      exact hl.2
    obtain ⟨h1, h2, -⟩ := stepAt_ok hok
    have hi := CaseRules.index_lt h1 h2
    have hd : ((t.line.drop (stepIndex t + 1)).filter accepts).length ≤ t.line.length - (stepIndex t + 1) := by
      have := List.length_filter_le accepts (t.line.drop (stepIndex t + 1))
      simpa using this
    unfold acceptancesAfter
    unfold stepIndex at hd ⊢
    split <;> omega
  · exact Nat.zero_le _

/-- A task at the place after a task's step, with its line: what is left of it is at most the acceptances after that
step. -/
theorem left_next {T R : Task} (hok : (stepAt T T.«at»).2 = true) (hRa : R.«at» = T.«at» + 1)
    (hRl : R.line = T.line) : left R ≤ acceptancesAfter T := by
  unfold left
  split
  · rename_i hlive
    have hokR : (stepAt R R.«at»).2 = true := by
      unfold live at hlive
      simp only [Bool.and_eq_true] at hlive
      exact hlive.2
    obtain ⟨hT1, -, -⟩ := stepAt_ok hok
    obtain ⟨hR1, hR2, hRs⟩ := stepAt_ok hokR
    rw [hRa] at hR1 hR2 hRs
    rw [hRl] at hR2 hRs
    have hsucc := index_succ hT1 hR1
    have hlt := CaseRules.index_lt hR1 hR2
    rw [hsucc] at hlt hRs
    have hsplit := acceptances_split T.line ((T.«at» - 1).toNatClampNeg + 1) hlt
    have hAR : acceptancesAfter R =
        ((T.line.drop ((T.«at» - 1).toNatClampNeg + 1 + 1)).filter accepts).length := by
      unfold acceptancesAfter stepIndex
      rw [hRl, hRa, hsucc]
    have hAT : acceptancesAfter T = ((T.line.drop ((T.«at» - 1).toNatClampNeg + 1)).filter accepts).length := rfl
    rw [hAR, hAT, hRa, hRs, hsplit]
    cases hg : accepts (T.line.getD ((T.«at» - 1).toNatClampNeg + 1) default)
    · simp only [Bool.false_and, Bool.false_eq_true, ↓reduceIte]
      omega
    · simp only [Bool.true_and, ↓reduceIte]
      split <;> omega
  · exact Nat.zero_le _

/-- A task at a task's place, with its line, waiting for something: what is left of it is at most the acceptances after
that step. -/
theorem left_held {T R : Task} (hRa : R.«at» = T.«at») (hRl : R.line = T.line) (hw : R.wait ≠ "") :
    left R ≤ acceptancesAfter T := by
  have hAR : acceptancesAfter R = acceptancesAfter T := by
    unfold acceptancesAfter stepIndex
    rw [hRa, hRl]
  unfold left
  split
  · have hw' : (R.wait == "") = false := by simpa using hw
    simp only [hw', Bool.and_false, Bool.false_eq_true, ↓reduceIte, Nat.add_zero]
    exact Nat.le_of_eq hAR
  · exact Nat.zero_le _

/-- A move on of a task at a step leaves it waiting for its attestation at its place, at the next place, or finished:
what is left of it is at most the acceptances after its step. -/
theorem moved_left {x : Stepping} {j : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hok : (stepAt (x.s.tasks.getD j default) (x.s.tasks.getD j default).«at»).2 = true) :
    left ((moveOn x j c n w).s.tasks.getD j default) ≤ acceptancesAfter (x.s.tasks.getD j default) := by
  have hat := C5Reach.passAttested_at x j hj
  have hline := C5Reach.passAttested_line x j hj
  generalize hT : x.s.tasks.getD j default = T at hok hat hline ⊢
  cases hp : (passAttested x j).1
  · -- the gate lets it through
    have hm := moveOn_through (c := c) (n := n) (w := w) hp
    dsimp only at hm
    have hids : (passAttested x j).2.s.tasks.map (·.id) = x.s.tasks.map (·.id) := (passAttested_frame x j).1.1.2.2.1
    have hjB : j < (passAttested x j).2.s.tasks.length := by rw [length_of_ids hids]; exact hj
    generalize hB : (passAttested x j).2 = B at hm hids hjB hat hline
    rw [hm]
    generalize hTB : B.s.tasks.getD j default = TB at hat hline ⊢
    split
    · -- past its line's end: finished
      simp only [emit_eq, tellEnded_spec]
      rw [getD_set_self hjB]
      refine Nat.le_trans (Nat.le_of_eq (left_of_state ?_)) (Nat.zero_le _)
      exact WaitsFrame.doneState_ne' _ _
    · -- the next place
      simp only [emit_eq]
      have hNB : (B.s.tasks.map (·.id)).Nodup := by rw [hids]; exact hN
      generalize hTp : ({ TB with «at» := TB.«at» + 1 } : Task) = T'
      generalize hLp : ({ Leaves B TB.id TB.«at» with s.tasks := B.s.tasks.set j T' } : Stepping) = L'
      have hT'id : T'.id = TB.id := by rw [← hTp]
      have hT'at : T'.«at» = TB.«at» + 1 := by rw [← hTp]
      have hT'line : T'.line = TB.line := by rw [← hTp]
      have hLt : L'.s.tasks = B.s.tasks.set j T' := by rw [← hLp]
      have hjL : j < L'.s.tasks.length := by rw [hLt, List.length_set]; exact hjB
      have hLj : L'.s.tasks.getD j default = T' := by rw [hLt]; exact getD_set_self hjB
      have hNL : (L'.s.tasks.map (·.id)).Nodup := by
        have e : L'.s.tasks.map (·.id) = B.s.tasks.map (·.id) := by
          rw [hLt]
          refine List.ext_getElem (by simp) fun i h1 h2 => ?_
          simp only [List.getElem_map, List.getElem_set]
          split
          · rename_i he
            subst he
            rw [hT'id, ← hTB]
            simp [List.getD_eq_getElem?_getD, hjB]
          · rfl
        rw [e]; exact hNB
      have hidx : taskIndex L'.s.tasks T'.id = (j, true) := by
        have := C5Frames.taskIndex_nodup hNL hjL
        rwa [hLj] at this
      have hshape := enter_shape L' T' false c "" n (by rw [hidx]; dsimp only; rw [hLj]; exact ⟨rfl, rfl, rfl⟩)
      unfold EnterShape WriteShape at hshape
      rw [hidx] at hshape
      obtain ⟨-, -, hR, -⟩ := hshape
      have hRat : ((enter L' T' false c "" n).s.tasks.getD j default).«at» = T.«at» + 1 ∧
          ((enter L' T' false c "" n).s.tasks.getD j default).line = T.line := by
        rcases hR with hR | ⟨u, hR, -, hua, hul⟩
        · rw [hR, hLj, hT'at, hT'line, hat, hline]
          exact ⟨rfl, rfl⟩
        · rw [hR, getD_set_self hjL, hua, hul, hT'at, hT'line, hat, hline]
          exact ⟨rfl, rfl⟩
      exact left_next hok hRat.1 hRat.2
  · -- the gate holds it: it waits for its attestation at its place
    have hm := moveOn_held (c := c) (n := n) (w := w) hp
    have hW := passAttested_held_wait hj hp
    have hR : (moveOn x j c n w).s.tasks.getD j default = (passAttested x j).2.s.tasks.getD j default := by
      rw [hm]
      split
      · rfl
      · simp only [emit_eq]
    rw [hR]
    exact left_held hat hline (by rw [hW]; decide)

/-- A task signed off: live, at an acceptance, waiting for nothing. -/
theorem signedOff_parts {s : State} {t : Task} (hs : signedOff s t = true) :
    (stepAt t t.«at»).2 = true ∧ t.state = TaskRunning ∧ t.wait = "" ∧ accepts (stepAt t t.«at»).1 = true := by
  unfold signedOff at hs
  generalize stepAt t t.«at» = q at hs ⊢
  obtain ⟨step, ok⟩ := q
  simp only [Bool.and_eq_true, beq_iff_eq] at hs
  exact ⟨hs.1.1.1.1, hs.1.1.1.2, hs.1.1.2, by unfold accepts; simpa using hs.1.2⟩

/-- The pass's move: a task signed off stands at an acceptance waiting for nothing, so its move lowers what is left of
it. -/
theorem pass_left {x : Stepping} {j : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hs : signedOff x.s (x.s.tasks.getD j default) = true) :
    left ((moveOn x j c n w).s.tasks.getD j default) + 1 ≤ left (x.s.tasks.getD j default) := by
  have hS := signedOff_parts hs
  have hm := moved_left (c := c) (n := n) (w := w) hj hN hS.1
  generalize x.s.tasks.getD j default = T at hS hm ⊢
  have hlive : live T = true := by
    unfold live
    rw [hS.2.1, hS.2.2.1, hS.1]
    decide
  have hT : left T = acceptancesAfter T + 1 := by
    unfold left
    rw [if_pos hlive, hS.2.2.2, hS.2.2.1]
    simp
  omega

/-- The attestation settle's move: a task waiting for its attestation counts no acceptance at its place, so its move
leaves no more of it. -/
theorem settle_left {x : Stepping} {j : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hr : (x.s.tasks.getD j default).state = TaskRunning)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation)
    (hok : (stepAt (x.s.tasks.getD j default) (x.s.tasks.getD j default).«at»).2 = true) :
    left ((moveOn x j c n w).s.tasks.getD j default) ≤ left (x.s.tasks.getD j default) := by
  have hm := moved_left (c := c) (n := n) (w := w) hj hN hok
  generalize x.s.tasks.getD j default = T at hr hw hok hm ⊢
  have hlive : live T = true := by
    unfold live
    rw [hr, hw, hok]
    decide
  have hT : left T = acceptancesAfter T := by
    unfold left
    rw [if_pos hlive, hw]
    have : (WaitAttestation == "") = false := by decide
    simp [this]
  omega

/-! ## What is left of a stepping -/

theorem sum_set (l : List Nat) (j v : Nat) (hj : j < l.length) : (l.set j v).sum + l.getD j 0 = l.sum + v := by
  induction l generalizing j with
  | nil => exact absurd hj (Nat.not_lt_zero _)
  | cons a l ih =>
    cases j with
    | zero => simp [List.set]; omega
    | succ j =>
      simp only [List.set, List.sum_cons, List.getD_cons_succ]
      have := ih j (by simpa using hj)
      omega

/-- A write of the task at `j` alone, but for passed tasks it makes done: the measure moves by what is left of that
task. -/
theorem measure_frame {j : Nat} {a b : Stepping} (hF : Frame j a b) (hj : j < a.s.tasks.length) :
    measure b + left (a.s.tasks.getD j default) = measure a + left (b.s.tasks.getD j default) := by
  have hlen : b.s.tasks.length = a.s.tasks.length := length_of_ids hF.1.2.2.1
  have hmap : b.s.tasks.map left = (a.s.tasks.map left).set j (left (b.s.tasks.getD j default)) := by
    refine List.ext_getElem (by simp [hlen]) fun i h1 h2 => ?_
    simp only [List.getElem_map, List.getElem_set]
    have hib : i < b.s.tasks.length := by simpa using h1
    have hia : i < a.s.tasks.length := by rw [← hlen]; exact hib
    have gb : b.s.tasks.getD i default = b.s.tasks[i] := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hib, Option.getD_some]
    have ga : a.s.tasks.getD i default = a.s.tasks[i] := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hia, Option.getD_some]
    split
    · rename_i he; subst he; rw [gb]
    · rename_i hne
      rcases hF.2 i (Ne.symm hne) with he | ⟨hp, he⟩
      · rw [← gb, he, ga]
      · rw [← gb, ← ga, he, left_of_state (t := a.s.tasks.getD i default) (by rw [hp]; exact running_ne_passed.symm)]
        exact left_of_state (by dsimp only; decide)
  have hg : (a.s.tasks.map left).getD j 0 = left (a.s.tasks.getD j default) := by
    simp only [List.getD_eq_getElem?_getD, List.getElem?_map, List.getElem?_eq_getElem hj, Option.map_some,
      Option.getD_some]
  unfold measure
  rw [hmap, ← hg]
  exact sum_set _ _ _ (by simpa using hj)

/-- A write that keeps each task or makes it done from passed keeps the measure. -/
theorem measure_whole {a b : Stepping} (hW : Whole a b) : measure b = measure a := by
  have hlen : b.s.tasks.length = a.s.tasks.length := length_of_ids hW.1.2.2.1
  unfold measure
  congr 1
  refine List.ext_getElem (by simp [hlen]) fun i h1 h2 => ?_
  simp only [List.getElem_map]
  have hib : i < b.s.tasks.length := by simpa using h1
  have hia : i < a.s.tasks.length := by rw [← hlen]; exact hib
  have gb : b.s.tasks.getD i default = b.s.tasks[i] := by
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hib, Option.getD_some]
  have ga : a.s.tasks.getD i default = a.s.tasks[i] := by
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hia, Option.getD_some]
  rcases hW.2 i with he | ⟨hp, he⟩
  · rw [← gb, he, ga]
  · rw [← gb, ← ga, he, left_of_state (t := a.s.tasks.getD i default) (by rw [hp]; exact running_ne_passed.symm)]
    exact left_of_state (by dsimp only; decide)

theorem measure_acceptedMove (p : Phase) (t : Task) (k : Nat) (x : Stepping) :
    measure (acceptedMove p t k x) = measure x := by
  unfold measure
  rw [acceptedMove_s]

/-- A rejoin leaves its task waiting for its join, or changes nothing. -/
theorem measure_rejoin (x : Stepping) (j : Nat) (hj : j < x.s.tasks.length) :
    measure (rejoinAttester x j) ≤ measure x := by
  rcases rejoin_cases x j hj with he | hw
  · rw [he]
    exact Nat.le_refl _
  · have := measure_frame (rejoin_frame x j).1 hj
    rw [left_of_wait hw] at this
    omega

/-- **The attestation settle never raises the measure.** -/
theorem measure_settle (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) :
    measure (settleAttestations x) ≤ measure x :=
  SignOffRest.settleAttestations_of (fun y => measure y ≤ measure x)
    (fun y hy => by
      have := measure_whole (whole_finishAttested y)
      omega)
    (fun y ti hy hti => by
      have := measure_rejoin y ti hti
      omega)
    (fun y ti c n w hy hti hNy hr hw hok => by
      have h1 := measure_frame (moveOn_frame y ti c n w hti hNy).1 hti
      have h2 := settle_left (c := c) (n := n) (w := w) hti hNy hr hw hok
      omega)
    (fun y p t k hy => by
      have := measure_acceptedMove p t k y
      omega)
    x hN (Nat.le_refl _)

/-- The pass's loop over its pair, the stepping and whether it moved a task: a property of the pair the loop's moves
keep, from the input and no move, holds of the pass's answer. -/
theorem settleSignOffs_of_pair (K : Stepping × Bool → Prop) (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (h0 : K (x, false))
    (hMove : ∀ (b : Stepping) (m : Bool) (ti : Nat), K (b, m) → ti < b.s.tasks.length →
      (b.s.tasks.map (·.id)).Nodup → signedOff b.s (b.s.tasks.getD ti default) = true →
      K (acceptedMove (stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at»).1.phase
        (b.s.tasks.getD ti default) b.effects.length
        (moveOn b ti (acceptedReport b.s (b.s.tasks.getD ti default)) default
          (endingOf b.s (b.s.tasks.getD ti default) Accepting
            (rowAt b.s.rows (b.s.tasks.getD ti default).id (b.s.tasks.getD ti default).«at»
              (stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at»).1.role)
            (entryRun b.s.runs (b.s.tasks.getD ti default).id (b.s.tasks.getD ti default).«at»
              (stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at»).1.role).1).2), true)) :
    K (settleSignOffs x) := by
  unfold settleSignOffs
  dsimp only [Id.run, pure, bind]
  split
  · exact h0
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  have hr : (List.range' [0:x.s.tasks.length].start [0:x.s.tasks.length].size
      [0:x.s.tasks.length].step).length = x.s.tasks.length := by simp [Std.Legacy.Range.size]
  refine SignOffRest.forIn_pos_of (List.range' [0:x.s.tasks.length].start [0:x.s.tasks.length].size
      [0:x.s.tasks.length].step) ((x, false) : Stepping × Bool) _
    (fun _ (r : Stepping × Bool) => K r ∧ r.1.s.tasks.map (·.id) = x.s.tasks.map (·.id))
    K ⟨h0, rfl⟩ ?_ (fun _ hb => hb.1)
  intro n hn r ⟨hK, hI⟩
  have hn' : n < x.s.tasks.length := by rw [← hr]; exact hn
  have hel : (List.range' [0:x.s.tasks.length].start [0:x.s.tasks.length].size
      [0:x.s.tasks.length].step).getD n default = n := by
    rw [SignOffRest.getD_range' hn]
    simp
  rw [hel]
  have hlt : n < r.1.s.tasks.length := by rw [length_of_ids hI]; exact hn'
  have hNr : (r.1.s.tasks.map (·.id)).Nodup := by rw [hI]; exact hN
  try dsimp only
  split
  · exact ⟨_, rfl, hK, hI⟩
  · rename_i hsigned
    have hs : signedOff r.1.s (r.1.s.tasks.getD n default) = true := by simpa using hsigned
    refine ⟨_, rfl, hMove r.1 r.2 n hK hlt hNr hs, ?_⟩
    show (acceptedMove _ _ _ (moveOn r.1 n _ _ _)).s.tasks.map (·.id) = x.s.tasks.map (·.id)
    rw [acceptedMove_s]
    exact ((moveOn_frame r.1 n _ _ _ hlt hNr).1.1.2.2.1).trans hI

/-- The pass's move of a task signed off lowers the measure by one at least. -/
theorem measure_move_signed {b : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hlt : ti < b.s.tasks.length) (hNb : (b.s.tasks.map (·.id)).Nodup)
    (hs : signedOff b.s (b.s.tasks.getD ti default) = true) : measure (moveOn b ti c n w) + 1 ≤ measure b := by
  have h1 := measure_frame (moveOn_frame b ti c n w hlt hNb).1 hlt
  have h2 := pass_left (c := c) (n := n) (w := w) hlt hNb hs
  omega

/-- **The pass lowers the measure where it moves a task.** -/
theorem measure_pass (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) :
    measure (settleSignOffs x).1 + (if (settleSignOffs x).2 then 1 else 0) ≤ measure x :=
  settleSignOffs_of_pair (fun r => measure r.1 + (if r.2 then 1 else 0) ≤ measure x) x hN (by simp)
    (fun b m ti hK hlt hNb hs => by
      have hb : measure b ≤ measure x := by
        dsimp only at hK
        split at hK <;> omega
      dsimp only
      rw [measure_acceptedMove]
      simp only [↓reduceIte]
      exact Nat.le_trans (measure_move_signed hlt hNb hs) hb)

/-- A pass that moved no task left the stepping as it was. -/
theorem settleSignOffs_unmoved (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (h : (settleSignOffs x).2 = false) : (settleSignOffs x).1 = x :=
  settleSignOffs_of_pair (fun r => r.2 = false → r.1 = x) x hN (fun _ => rfl)
    (fun _ _ _ _ _ _ _ hc => absurd hc (by simp)) h

/-- A pass that moved a task changed the stepping: it lowered the measure. -/
theorem settleSignOffs_moved (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (h : (settleSignOffs x).2 = true) : (settleSignOffs x).1 ≠ x := by
  intro he
  have hp := measure_pass x hN
  rw [h, he] at hp
  simp only [↓reduceIte] at hp
  omega

/-- The pass run to rest keeps every task's id. -/
theorem rest_ids (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) :
    (settleSignOffsToRest x).s.tasks.map (·.id) = x.s.tasks.map (·.id) :=
  SignOffRest.settleSignOffsToRest_induct (fun y => y.s.tasks.map (·.id) = x.s.tasks.map (·.id))
    (fun y hy => (SignOffRest.signOffLoop_ids y (by rw [hy]; exact hN)).trans hy)
    (fun _ y hy _ _ => ((settled_settle _ (by rw [hy]; exact hN)).2.2.1).trans hy) x rfl

/-- Where no task stands signed off, the pass run to rest changes nothing. -/
theorem rest_none (x : Stepping)
    (hn : ∀ k, k < x.s.tasks.length → signedOff x.s (x.s.tasks.getD k default) = false) :
    settleSignOffsToRest x = x := by
  unfold settleSignOffsToRest
  simp only [signOffRounds, SignOffRest.settleSignOffs_none x hn, Bool.false_and, Bool.false_eq_true, ↓reduceIte]

/-! ## The rounds end -/

/-- **Past the measure, more rounds change nothing**: each round that goes on lowers the measure. -/
theorem rounds_stable : ∀ (n : Nat) (x : Stepping), (x.s.tasks.map (·.id)).Nodup → measure x < n →
    ∀ k, signOffRounds (n + k) x = signOffRounds n x
  | 0, _, _, h, _ => absurd h (Nat.not_lt_zero _)
  | n + 1, x, hN, h, k => by
    have hp := measure_pass x hN
    have hids := SignOffRest.signOffLoop_ids x hN
    unfold signOffLoop at hids
    rw [show n + 1 + k = (n + k) + 1 by omega]
    simp only [signOffRounds]
    generalize hq : settleSignOffs x = q at hp hids ⊢
    obtain ⟨out, moved⟩ := q
    dsimp only at hp hids ⊢
    split
    · rename_i hc
      simp only [Bool.and_eq_true] at hc
      rw [hc.1] at hp
      simp only [↓reduceIte] at hp
      have hNo : (out.s.tasks.map (·.id)).Nodup := by rw [hids]; exact hN
      have hNs : ((settleAttestations out).s.tasks.map (·.id)).Nodup := by
        rw [(settled_settle out hNo).2.2.1]; exact hNo
      have hs := measure_settle out hNo
      exact rounds_stable n _ hNs (by omega) k
    · rfl

/-- What is left of a stepping is at most the steps of all its lines. -/
theorem measure_le (x : Stepping) : measure x ≤ (x.s.tasks.map (·.line.length)).sum := by
  unfold measure
  generalize x.s.tasks = l
  induction l with
  | nil => simp
  | cons t l ih =>
    simp only [List.map_cons, List.sum_cons]
    have := left_le t
    omega

/-- **The bound is never reached** (Go's `settleSignOffsToRest`, which loops with no bound): at every stepping whose
tasks' ids are distinct, the copy's rounds are past the measure, so any more rounds give the same stepping. -/
theorem rested (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (k : Nat) :
    signOffRounds ((x.s.tasks.map (·.line.length)).sum + 1 + k) x = settleSignOffsToRest x :=
  rounds_stable _ x hN (by have := measure_le x; omega) k

/-- info: 'Workflow.SignOffRestEnds.measure_settle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms measure_settle
/-- info: 'Workflow.SignOffRestEnds.measure_pass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms measure_pass
/-- info: 'Workflow.SignOffRestEnds.rounds_stable' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rounds_stable
/-- info: 'Workflow.SignOffRestEnds.rested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rested
/-- info: 'Workflow.SignOffRestEnds.rest_none' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rest_none

end Workflow.SignOffRestEnds
