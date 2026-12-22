import Cores.Workflow.SettleAttest
import Cores.Workflow.SignOffRest
import Cores.Workflow.ProgressCloseAvail

/-!
# A sign-off is of one visit: what the settle's moves leave of the sign-offs (INFRA-6532 S4)

The visit guard (`clearSignOff`, Go's `enter`) clears the completion of the acceptance's row when a task enters its
owner's acceptance, so no settle reads a sign-off of an earlier visit as this visit's (`signedOff`). The settle's
fixpoint bound (`SettleFixpoint.lean`) reads that the settle's moves leave no task signed off. This module states what
each move writes of the rows and of the task it moves:

- `moveOn_rows_other`, `rejoin_rows_other`, `finishAttested_rows` (E1): a move on and a rejoin write the rows of the
  task they move alone, and the finish writes no row.
- `moveOn_not_signed` (E2), `rejoin_not_signed` (E3): a move on leaves its task not signed off (held at the gate, made
  done, or entered, `entry_not_signed`); a rejoin leaves it waiting for its join, or changes nothing.
- `settlePass_noSigned` (E4), `settleSignOffs_noSigned` (E5): no pass makes a task stand signed off, and after a
  sign-off pass that no hold held no task stands signed off (`NoSigned`, in `Proofs.lean`).
- `settlePass_holds` (E6): the pass of the attestation settle writes neither Lingers nor what a hold on the acceptance
  reads (`signOffHeld`: Beneath, Resting, OpenChildren), through `Progress.Close.Fields`.
- `settle_off`: on a plan that does not attest the settle is the sign-off pass alone.
- The report that would complete an acceptance's row, its task's or another's, is refused by the acceptance report
  guard (ACCEPTANCE_IS_SIGN_OFF); its counter-cases without the guard are `Faults/AcceptanceReport.lean`'s plants.
-/

namespace Workflow

/-! ## `Fields` through the pass of the attestation settle

`Progress.Close.Fields` (`ProgressCloseAvail.lean`) is proved through every function the close calls, one lemma per
function chosen by the head of the term (`fields_step`). These are the lemmas of the functions the pass calls besides,
under the names `fields_step` looks for. -/

namespace Progress.Close

theorem Fields.finishAttested {a st : Stepping} (h : Fields a st) : Fields a (Workflow.finishAttested st) := by
  obtain ⟨tasks, told, ra, L, hs⟩ := finishRounds_held (st.s.tasks.length + 1) st
  have hs' : (Workflow.finishAttested st).s = { st.s with tasks, told, runningAgents := ra, lastEffect := L } := hs
  unfold Fields at h ⊢
  rw [hs']
  exact h

theorem Fields.queueAttestationRead {a st : Stepping} {s' : State} {t : Task} (h : Fields a st) :
    Fields a (Workflow.queueAttestationRead st s' t) := by
  fields_unfold [Workflow.queueAttestationRead]
  repeat' fields_step

theorem Fields.mergeAttested {a st : Stepping} {ti : Nat} (h : Fields a st) :
    Fields a (Workflow.mergeAttested st ti).2 := by
  rw [SettleAttest.mergeAttested_reads]
  dsimp only
  split
  · exact Fields.finishAttested h
  · exact Fields.queueAttestationRead (Fields.finishAttested h)

theorem Fields.waitAttestation {a st : Stepping} {ti : Nat} (h : Fields a st) :
    Fields a (Workflow.waitAttestation st ti) := by
  fields_unfold [Workflow.waitAttestation]
  repeat' fields_step

theorem Fields.passAttested {a st : Stepping} {ti : Nat} (h : Fields a st) :
    Fields a (Workflow.passAttested st ti).2 := by
  show FieldsP a _
  fields_unfold [Workflow.passAttested]
  repeat' fields_step

theorem Fields.moveOn {a st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Fields a st) :
    Fields a (Workflow.moveOn st ti c n w) := by
  fields_unfold [Workflow.moveOn]
  repeat' fields_step

theorem Fields.acceptedMove {a st : Stepping} {p : Phase} {t : Task} {n : Nat} (h : Fields a st) :
    Fields a (Workflow.acceptedMove p t n st) := by
  unfold Workflow.acceptedMove
  split
  · exact h
  · exact h

theorem Fields.settlePass {a st : Stepping} (h : Fields a st) : Fields a (Workflow.settlePass st) := by
  fields_unfold [Workflow.settlePass]
  repeat' fields_step

end Progress.Close

namespace SignOffVisit

open SettleFrame SettleAttest

/-! ## The rows a move writes -/

/-- (E1) A move on of the task at `j` writes the rows of that task alone. -/
theorem moveOn_rows_other {x : Stepping} {j : Nat} {c : Handoff} {n : Notice} {w : StepRecord} {id : String}
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) (hid : id ≠ (x.s.tasks.getD j default).id)
    (p : Int64) (r : String) : rowAt (moveOn x j c n w).s.rows id p r = rowAt x.s.rows id p r :=
  rowAt_of (rowsOf_moveOn x j c n w hj hN (Ne.symm hid)) p r

/-- (E1) A rejoin of the task at `j` writes the rows of that task alone. -/
theorem rejoin_rows_other {x : Stepping} {j : Nat} {id : String} (hid : id ≠ (x.s.tasks.getD j default).id)
    (p : Int64) (r : String) : rowAt (rejoinAttester x j).s.rows id p r = rowAt x.s.rows id p r :=
  rowAt_of (rowsOf_rejoin x j (Ne.symm hid)) p r

/-- (E1) The finish writes no row. -/
theorem finishAttested_rows (x : Stepping) : (finishAttested x).s.rows = x.s.rows :=
  (finishAttested_rows_view x).1

/-! ## A task signed off

`NoSigned`, `SignIdle`, `signedOff_eq` and the readings of `signedOff` (`signedOff_of_wait`, `_of_state`, `_of_phase`,
`_of_row`), `id_ne_of_nodup`, `signIdle_step`, `entry_frame` and `entry_not_signed` are in `Proofs.lean`, whose report
clauses read them. -/

/-- `signedOff` of a stepping an effect was emitted from: the emit writes no task and no row. -/
theorem signedOff_emit (X : Stepping) (e : Effect) (j : Nat) :
    signedOff (emit X e).2.s ((emit X e).2.s.tasks.getD j default) = signedOff X.s (X.s.tasks.getD j default) :=
  signedOff_rows rfl _

/-- A task a step left as it was or made done is signed off only as before, its rows unchanged. -/
theorem signedOff_doneOrSame {a b : State} {x y : Task} (h : DoneOrSame x y)
    (hrows : ∀ p r, rowAt b.rows x.id p r = rowAt a.rows x.id p r) (hx : signedOff a x = false) :
    signedOff b y = false := by
  rcases h with rfl | ⟨-, rfl⟩
  · rw [signedOff_eq, hrows, ← signedOff_eq]
    exact hx
  · exact signedOff_of_state (by show TaskDone ≠ TaskRunning; decide)

/-- No task stands signed off after a step that keeps the ids, writes the rows of the task at `j` alone, leaves every
other task as it was or made done, and leaves the task at `j` not signed off. -/
theorem noSigned_frame {a b : Stepping} {j : Nat} (hF : Frame j a b) (hN : (a.s.tasks.map (·.id)).Nodup)
    (hjl : j < a.s.tasks.length)
    (hrows : ∀ id, id ≠ (a.s.tasks.getD j default).id → ∀ p r, rowAt b.s.rows id p r = rowAt a.s.rows id p r)
    (hj : signedOff b.s (b.s.tasks.getD j default) = false) (h : NoSigned a.s) : NoSigned b.s := by
  intro k hk
  by_cases hkj : k = j
  · subst hkj
    exact hj
  · have hka : k < a.s.tasks.length := by rw [← hF.1.length]; exact hk
    exact signedOff_doneOrSame (hF.2 k hkj) (hrows _ (id_ne_of_nodup hN hka hjl hkj)) (h k hka)

/-- (E2) A move on leaves the task it moves not signed off: held at the merge's gate it waits for its attestation;
moved past its last place it is passed or done; moved on, the entry leaves it not signed off (`entry_not_signed`, the
visit guard). -/
theorem moveOn_not_signed {x : Stepping} {j : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) :
    signedOff (moveOn x j c n w).s ((moveOn x j c n w).s.tasks.getD j default) = false := by
  obtain ⟨hF, hH⟩ := SettleFrame.passAttested_frame x j
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize passAttested x j = p at hF hH ⊢
  obtain ⟨held, st1⟩ := p
  dsimp only at hF hH
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    have hl1 : j < st1.s.tasks.length := by rw [hF.1.length]; exact hj
    have hN1 : (st1.s.tasks.map (·.id)).Nodup := by rw [hF.1.2.2.1]; exact hN
    generalize hT : st1.s.tasks.getD j default = T
    have hMt := (SettleFrame.same_mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted).1
    generalize mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted = st2 at hMt ⊢
    have hl2 : j < st2.s.tasks.length := by rw [hMt]; exact hl1
    have hN2 : (st2.s.tasks.map (·.id)).Nodup := by rw [hMt]; exact hN1
    have hT2 : st2.s.tasks.getD j default = T := by rw [hMt, hT]
    split
    · rw [signedOff_emit]
      apply signedOff_of_state
      rw [tellEnded_spec]
      show ((putTask (forgetRunningAgent st2 T.id).s.tasks j _).getD j default).state ≠ TaskRunning
      rw [putTask, getD_set_self_proof (by rw [(SettleFrame.same_forgetRunningAgent st2 T.id).1]; exact hl2)]
      show doneState _ _ ≠ TaskRunning
      unfold doneState
      split <;> decide
    · have hti : (taskIndex st2.s.tasks ({ T with «at» := T.«at» + 1 } : Task).id).1 = j := by
        show (taskIndex st2.s.tasks T.id).1 = j
        rw [← hT2, SettleFrame.taskIndex_nodup hN2 hl2]
      obtain ⟨-, -, -, hE⟩ := enters (B := st2) (i := j) (T' := { T with «at» := T.«at» + 1 })
        (by rw [hT2]) hti hl2 false c "" n
      rw [signedOff_emit]
      exact entry_not_signed hE hl2
  · simp only [↓reduceIte]
    have hw := (hH rfl hj).1
    split
    · rw [signedOff_emit]
      exact signedOff_of_wait (by rw [hw]; decide)
    · exact signedOff_of_wait (by rw [hw]; decide)

/-- (E3) A rejoin leaves its task waiting for its join, so not signed off; or it changes nothing. -/
theorem rejoin_not_signed {x : Stepping} {j : Nat} (hj : j < x.s.tasks.length) :
    signedOff (rejoinAttester x j).s ((rejoinAttester x j).s.tasks.getD j default) = false ∨
      rejoinAttester x j = x := by
  rcases (rejoin_frame x j).2 with h | ⟨hi, -⟩
  · exact Or.inr h
  by_cases hok : (stepAt (x.s.tasks.getD j default) (firstAttesting (x.s.tasks.getD j default))).2 = true
  · left
    rw [rejoin_full x j hi hok]
    apply signedOff_of_wait
    show ((x.s.tasks.set j (Rejoined (x.s.tasks.getD j default))).getD j default).wait ≠ ""
    rw [SettleFrame.getD_set_self hj]
    show WaitJoin ≠ ""
    decide
  · exact Or.inr (rejoin_noop x j (by simpa using hok))

/-! ## No pass makes a task stand signed off -/

/-- (E4) No pass of the attestation settle makes a task stand signed off: the finish writes no row and makes tasks done
(`finishAttested_rows`); a rejoin and a move write the rows of the task they move alone (E1) and leave it not signed
off (E2, E3); the mark of the accepted place writes the effects alone. -/
theorem settlePass_noSigned (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (h : NoSigned x.s) :
    NoSigned (settlePass x).s :=
  (SignOffRest.settlePass_of (fun st => NoSigned st.s ∧ (st.s.tasks.map (·.id)).Nodup)
    (fun st hK => by
      obtain ⟨hK, hNs⟩ := hK
      have hW := whole_finishAttested st
      refine ⟨fun k hk => signedOff_doneOrSame (hW.2 k) (fun p r => by rw [finishAttested_rows])
        (hK k (by rw [← hW.1.length]; exact hk)), by rw [hW.1.2.2.1]; exact hNs⟩)
    (fun st ti hK hti => by
      obtain ⟨hK, hNs⟩ := hK
      have hF := (rejoin_frame st ti).1
      refine ⟨?_, by rw [hF.1.2.2.1]; exact hNs⟩
      rcases rejoin_not_signed hti with hj | heq
      · exact noSigned_frame hF hNs hti (fun id hid p r => rejoin_rows_other hid p r) hj hK
      · rw [heq]; exact hK)
    (fun st ti c n w hK hti _ _ _ _ => by
      obtain ⟨hK, hNs⟩ := hK
      have hF := (moveOn_frame st ti c n w hti hNs).1
      exact ⟨noSigned_frame hF hNs hti (fun id hid p r => moveOn_rows_other hti hNs hid p r)
        (moveOn_not_signed hti hNs) hK, by rw [hF.1.2.2.1]; exact hNs⟩)
    (fun st p t n hK => by
      show NoSigned (acceptedMove p t n st).s ∧ ((acceptedMove p t n st).s.tasks.map (·.id)).Nodup
      rw [acceptedMove_s]
      exact hK)
    x hN ⟨h, hN⟩).1

/-- (E5) After the owner's sign-off pass no task stands signed off, where neither the linger nor a hold held it: the
loop reads each task once, in order, and a task it moves is not signed off after its move (E2), while the move writes
the rows of that task alone and leaves every other task as it was or made done (E1), so no task the loop passed
stands signed off again. -/
theorem settleSignOffs_noSigned (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hb : (x.s.lingers || signOffHeld x.s) = false) : NoSigned (settleSignOffs x).s := by
  unfold settleSignOffs
  dsimp only [Id.run, pure, bind]
  simp only [hb, Bool.false_eq_true, ↓reduceIte]
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  have hr : (List.range' [0:x.s.tasks.length].start [0:x.s.tasks.length].size
      [0:x.s.tasks.length].step).length = x.s.tasks.length := by simp [Std.Legacy.Range.size]
  refine SignOffRest.forIn_pos_of (List.range' [0:x.s.tasks.length].start [0:x.s.tasks.length].size
      [0:x.s.tasks.length].step) x _
    (fun n (r : Stepping) => r.s.tasks.map (·.id) = x.s.tasks.map (·.id) ∧
      ∀ k, k < n → k < r.s.tasks.length → signedOff r.s (r.s.tasks.getD k default) = false)
    (fun r => NoSigned r.s) ⟨rfl, fun k hk _ => absurd hk (Nat.not_lt_zero k)⟩ ?_ ?_
  · intro n hn r ⟨hI, hK⟩
    have hn' : n < x.s.tasks.length := by rw [← hr]; exact hn
    have hel : (List.range' [0:x.s.tasks.length].start [0:x.s.tasks.length].size
        [0:x.s.tasks.length].step).getD n default = n := by
      rw [SignOffRest.getD_range' hn]
      simp
    rw [hel]
    have hlt : n < r.s.tasks.length := by rw [length_of_ids hI]; exact hn'
    have hNr : (r.s.tasks.map (·.id)).Nodup := by rw [hI]; exact hN
    try dsimp only
    split
    · rename_i hns
      have hs : signedOff r.s (r.s.tasks.getD n default) = false := by simpa using hns
      refine ⟨_, rfl, hI, fun k hk hkl => ?_⟩
      rcases Nat.lt_succ_iff_lt_or_eq.mp hk with hk | rfl
      · exact hK k hk hkl
      · exact hs
    · refine ⟨_, rfl, ?_, fun k hk hkl => ?_⟩
      · rw [acceptedMove_s]
        exact ((moveOn_frame r n _ _ _ hlt hNr).1.1.2.2.1).trans hI
      · rw [acceptedMove_s] at hkl ⊢
        rcases Nat.lt_succ_iff_lt_or_eq.mp hk with hk | rfl
        · have hkn : k ≠ n := Nat.ne_of_lt hk
          have hkr : k < r.s.tasks.length := by
            rw [← (moveOn_frame r n _ _ _ hlt hNr).1.1.length]; exact hkl
          exact signedOff_doneOrSame ((moveOn_frame r n _ _ _ hlt hNr).1.2 k hkn)
            (fun p rl => moveOn_rows_other hlt hNr (id_ne_of_nodup hNr hkr hlt hkn) p rl) (hK k hk hkr)
        · exact moveOn_not_signed hlt hNr
  · intro r ⟨hI, hK⟩ k hk
    exact hK k (by rw [hr, ← length_of_ids hI]; exact hk) hk


/-! ## The holds the pass leaves -/

/-- (E6) The pass of the attestation settle writes neither Lingers nor what a hold on the acceptance reads. -/
theorem settlePass_holds (x : Stepping) :
    (settlePass x).s.lingers = x.s.lingers ∧ signOffHeld (settlePass x).s = signOffHeld x.s := by
  obtain ⟨-, hl, -, hb, hr, hc, -, hp, -, -, -, he⟩ :=
    Progress.Close.Fields.settlePass (Progress.Close.Fields.refl x)
  refine ⟨hl, ?_⟩
  unfold signOffHeld acceptanceHoldOf childrenAreTaskInputs
  rw [hb, hr, hc, hp, he]

/-- info: 'Workflow.SignOffVisit.moveOn_rows_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveOn_rows_other
/-- info: 'Workflow.SignOffVisit.rejoin_rows_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoin_rows_other
/-- info: 'Workflow.SignOffVisit.finishAttested_rows' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms finishAttested_rows
/-- info: 'Workflow.SignOffVisit.moveOn_not_signed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveOn_not_signed
/-- info: 'Workflow.SignOffVisit.rejoin_not_signed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoin_not_signed
/-- info: 'Workflow.SignOffVisit.settlePass_noSigned' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settlePass_noSigned
/--
info: 'Workflow.SignOffVisit.settleSignOffs_noSigned' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleSignOffs_noSigned
/-- info: 'Workflow.SignOffVisit.settlePass_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settlePass_holds

end SignOffVisit

open SettleFrame in
/-- On a plan that does not attest the settle is the owner's sign-off pass alone: the pass changes nothing, and after
the first sign-off pass no task stands signed off unless the linger or a hold held that pass
(`SignOffVisit.settleSignOffs_noSigned`), so the second round changes nothing. Go's `settleAttestations`
(`core/workflow/attest.go`) runs `settleSignOffs` first in each round. -/
theorem settle_off {st : Stepping} (h : st.s.attests = false) (hN : (st.s.tasks.map (·.id)).Nodup) :
    settleAttestations st = settleSignOffs st := by
  have hA : (settleSignOffs st).s.attests = false :=
    SignOffRest.settleSignOffs_of (fun y => y.s.attests = false)
      (fun y _ _ _ _ _ _ _ hy => by
        show (acceptedMove _ _ _ (moveOn y _ _ _ _)).s.attests = false
        rw [acceptedMove_s, SettleAttest.moveOn_attests]
        exact hy) st h
  have hS : settleSignOffs (settleSignOffs st) = settleSignOffs st := by
    cases hb : (st.s.lingers || signOffHeld st.s)
    · exact SignOffRest.settleSignOffs_none _ (SignOffVisit.settleSignOffs_noSigned st hN hb)
    · rw [SignOffRest.settleSignOffs_idle st hb]
      exact SignOffRest.settleSignOffs_idle st hb
  have h1 : attestRound st = settleSignOffs st := by rw [SettleRepeat.attestRound_eq, pass_idle _ (Or.inl hA)]
  have h2 : attestRound (settleSignOffs st) = settleSignOffs st := by
    rw [SettleRepeat.attestRound_eq, hS, pass_idle _ (Or.inl hA)]
  have h3 : ∀ f, settleRounds f (settleSignOffs st) = settleSignOffs st := fun f =>
    SettleRepeat.settleRounds_inv (fun x => x = settleSignOffs st) (fun x hx => by rw [hx, h2]) f _ rfl
  unfold settleAttestations settleRounds
  dsimp only
  rw [h1, h3, ite_self]

/-- info: 'Workflow.settle_off' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_off

end Workflow
