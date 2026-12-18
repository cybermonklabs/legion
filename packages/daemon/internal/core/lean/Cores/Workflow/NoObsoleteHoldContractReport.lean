import Cores.Workflow.NoObsoleteHoldContractEnter
import Cores.Workflow.PullRequestRules

/-!
# The loader's contract through a report and a pull request event

A report the rules refuse emits its refusal and, spent, applies its key; a taken report is `afterTaken`
(`Proofs.report_afterTaken`) then the settle of the attestations. `afterTaken` keeps `CK` where the task it moves stands
at a step whose work stands once its row is written (`ReportStepStands`): the move holds the task for its attestation
at the merge's gate, or returns its failed inputs, on that row. `ReportStepStands` follows from LEGION's decision of
2026-12-18 03:24Z and the contract's `sorted` (`reportStepStands`). A pull request event moves its task only on the
row of the task's own step, which holds a completion (LEGION's rule of 2026-12-18 03:02Z, #10082,
`pull_request_moves_on_own_row`), so under the contract's `completed` that row completed and the task stands at a step
whose work stands (`moveStands_of_row`, `pull_move_stands`).
-/

namespace Workflow.NoObsoleteHold

open SettleAttest DoneOnly

set_option linter.unusedSimpArgs false

/-- The task a report moves stands at a step whose work stands once the report's row is written: the move holds it
for its attestation on that row (the merge's gate, `passAttested`, or the return of its failed inputs,
`returnAttested`). -/
def ReportStepStands (s : State) (at_ : Core.Time) (r : Report) : Prop :=
  Taken s r → Case.current s r = true → (Case.task s r).state = TaskRunning →
    WorkStandsDoc { s with rows := putRow s.rows (completedRow s at_ r) } (Case.task s r)

/-- A task whose own step's row holds a completion, under the contract's `completed`, stands at a step whose work stands:
that row is kept (`PullRequestRules.stepRow_kept`), so it completed. -/
theorem moveStands_of_row {s : State} {x : Stepping} {i : Nat} (h : HoldContract s) (ht : x.s.tasks = s.tasks)
    (hr : x.s.rows = s.rows)
    (hrow : ¬ ((stepRow s (s.tasks.getD i default)).commit == "" &&
      (stepRow s (s.tasks.getD i default)).record == "") = true) :
    MoveStands x i := by
  intro _
  rw [ht]
  refine workStands_congr hr (Or.inl ?_)
  have hc : (stepRow s (s.tasks.getD i default)).commit ≠ "" ∨ (stepRow s (s.tasks.getD i default)).record ≠ "" := by
    by_cases h1 : (stepRow s (s.tasks.getD i default)).commit = ""
    · exact Or.inr fun h2 => hrow (by rw [h1, h2]; rfl)
    · exact Or.inl h1
  exact h.completed _ (PullRequestRules.stepRow_kept s _ hc) hc

/-- LEGION's rule of 2026-12-18 03:02Z (#10082, `pull_request_moves_on_own_row`) and the contract's `completed`: the task
a pull request event moves stands at a step whose work stands. -/
theorem pull_move_stands (s : State) (e : Event) (h : HoldContract s) (hk : e.kind = EventPullRequest)
    (hm : (step s e).1.tasks ≠ s.tasks) :
    ∃ ti, PullRequestRules.namedTask s e.pullRequest = some ti ∧ WorkStandsDoc s (s.tasks.getD ti default) := by
  obtain ⟨ti, hn, hJ, -, hc, -⟩ := pull_request_moves_on_own_row s e hk hm
  exact ⟨ti, hn, Or.inl (hc h.completed)⟩

theorem completedRow_completed (s : State) (t : Core.Time) (r : Report) : (completedRow s t r).completed = t := by
  unfold completedRow ratedRow
  dsimp only
  split <;> split <;> rfl

theorem reviewedHead_completed (s : State) (row : Row) (entry : Run) (r : Report) :
    (reviewedHead s row entry r).completed = row.completed := by
  unfold reviewedHead
  repeat' split
  all_goals rfl

theorem keepEvidence_frame (st : Stepping) (kept : List Attestation) :
    (Workflow.keepEvidence st kept).s.rows = st.s.rows ∧ (Workflow.keepEvidence st kept).s.tasks = st.s.tasks := by
  unfold Workflow.keepEvidence
  refine forIn_invariant _ _ _ (fun x : Stepping => x.s.rows = st.s.rows ∧ x.s.tasks = st.s.tasks) ⟨rfl, rfl⟩ ?_
  intro a b hb
  exact hb

/-- What a task keeps of the task it was: id, place, line and state. -/
def SameAt (u v : Task) : Prop := u.id = v.id ∧ u.«at» = v.«at» ∧ u.line = v.line ∧ u.state = v.state

theorem keepAttestations_frame (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    (Workflow.keepAttestations st ti r kept).s.rows = st.s.rows ∧
    (Workflow.keepAttestations st ti r kept).s.tasks.length = st.s.tasks.length ∧
    ∀ i, SameAt ((Workflow.keepAttestations st ti r kept).s.tasks.getD i default) (st.s.tasks.getD i default) := by
  obtain ⟨e1, e2⟩ := keepEvidence_frame st kept
  rw [keepAttestations_eq]
  split
  · exact ⟨e1, by rw [e2], fun i => by rw [e2]; exact ⟨rfl, rfl, rfl, rfl⟩⟩
  · refine ⟨e1, by simp [putTask, e2], fun i => ?_⟩
    dsimp only
    rw [e2, putTask]
    by_cases hi : i = ti
    · subst hi
      by_cases hl : i < st.s.tasks.length
      · rw [getD_set_self' hl, joinedOf_eq]; exact ⟨rfl, rfl, rfl, rfl⟩
      · rw [List.set_eq_of_length_le (by omega)]; exact ⟨rfl, rfl, rfl, rfl⟩
    · rw [SettleFrame.getD_set_ne hi]; exact ⟨rfl, rfl, rfl, rfl⟩

/-- The stepping `takenSt` writes before it keeps the evidence: the key spent, the row written, `movedAt` the time,
the run's owed task closed as advanced. -/
def takenBase (s : State) (at_ : Core.Time) (r : Report) : Stepping :=
  Workflow.closeOwed {
      s := { s with
        applied := putApplied s.applied { key := r.key, report := r.body },
        rows := putRow s.rows (completedRow s at_ r), movedAt := at_ },
      effects := [], «at» := at_ }
    (fun o => o.task == (Case.entry s r).task && o.place == (Case.entry s r).place && o.role == r.role &&
      o.entry == (Case.entry s r).entry) Core.Advanced

theorem takenSt_eq (s : State) (at_ : Core.Time) (r : Report) :
    takenSt s at_ r = if (Case.current s r && s.attests) = true then
      Workflow.keepAttestations (takenBase s at_ r) (Case.index s r) r (keptOf s r) else takenBase s at_ r := by
  unfold takenSt takenBase
  split <;> rfl

/-- `takenSt` writes the report's row and keeps every task's id, place, line and state. -/
theorem takenSt_frame (s : State) (at_ : Core.Time) (r : Report) :
    (takenSt s at_ r).s.rows = putRow s.rows (completedRow s at_ r) ∧
    (takenSt s at_ r).s.tasks.length = s.tasks.length ∧
    ∀ i, SameAt ((takenSt s at_ r).s.tasks.getD i default) (s.tasks.getD i default) := by
  have hb : (takenBase s at_ r).s.rows = putRow s.rows (completedRow s at_ r) ∧
      (takenBase s at_ r).s.tasks = s.tasks := by
    unfold takenBase; rw [closeOwed_eq]; exact ⟨rfl, rfl⟩
  rw [takenSt_eq]
  split
  · obtain ⟨k1, k2, k3⟩ := keepAttestations_frame (takenBase s at_ r) (Case.index s r) r (keptOf s r)
    rw [hb.2] at k2 k3
    exact ⟨k1.trans hb.1, k2, k3⟩
  · exact ⟨hb.1, by rw [hb.2], fun i => by rw [hb.2]; exact ⟨rfl, rfl, rfl, rfl⟩⟩

theorem cur_of {b : Bool} (h : ¬ (!b) = true) : b = true := by simpa using h

/-- The task a current report moves stands at a step whose work stands once the report's row is written. -/
theorem takenSt_moveStands {s : State} {at_ : Core.Time} {r : Report} (hR : ReportStepStands s at_ r)
    (hT : Taken s r) (hc : Case.current s r = true) : MoveStands (takenSt s at_ r) (Case.index s r) := by
  obtain ⟨hrows, -, hti⟩ := takenSt_frame s at_ r
  obtain ⟨i1, i2, i3, i4⟩ := hti (Case.index s r)
  intro hr
  rw [i4] at hr
  have hw := hR hT hc hr
  refine workStands_congr (s := { s with rows := putRow s.rows (completedRow s at_ r) }) hrows ?_
  exact stands_congr i1.symm i2.symm i3.symm hw

theorem MoveStands.putRow {x : Stepping} {i : Nat} {R : Row} (hm : MoveStands x i) (hc : R.completed ≠ 0) :
    MoveStands { x with s.rows := Workflow.putRow x.s.rows R } i := by
  intro hr
  have hw := hm hr
  unfold WorkStandsDoc stepRow at hw ⊢
  dsimp only at hw ⊢
  rcases rowAt_putRow x.s.rows R (x.s.tasks.getD i default).id (x.s.tasks.getD i default).«at»
    (stepAt (x.s.tasks.getD i default) (x.s.tasks.getD i default).«at»).1.role with e | e
  · rw [e]; exact hw
  · rw [e]; exact Or.inl hc

theorem CK.takenSt {s : State} {at_ : Core.Time} {r : Report} (h : HoldContract s) (hat : at_ ≠ 0) :
    CK (takenSt s at_ r) := by
  have h0 := CK.of_contract h [] at_
  have hc : (completedRow s at_ r).completed ≠ 0 := by rw [completedRow_completed]; exact hat
  have hrow : CK {
      s := { s with
        applied := putApplied s.applied { key := r.key, report := r.body },
        rows := putRow s.rows (completedRow s at_ r), movedAt := at_ },
      effects := [], «at» := at_ } :=
    CK.row (x := { s := s, effects := [], «at» := at_ }) h0 rfl rfl rfl rfl rfl rfl rfl rfl
      fun _ => ⟨fun _ => hc, Or.inl hc⟩
  have hB : CK (takenBase s at_ r) := CK.closeOwed hrow
  rw [takenSt_eq]
  split
  · exact CK.keepAttestations hB
  · exact hB

theorem CK.afterTaken {s : State} {at_ : Core.Time} {r : Report} (h : HoldContract s) (hat : at_ ≠ 0)
    (hT : Taken s r) (hR : ReportStepStands s at_ r) : CK (Workflow.afterTaken s at_ r) := by
  have hc : (completedRow s at_ r).completed ≠ 0 := by rw [completedRow_completed]; exact hat
  have hlt : Case.index s r < s.tasks.length := (taskIndex_found_proof (OfTask.bools hT.1.1.1).2.1).1
  have h0 : CK (Workflow.takenSt s at_ r) := CK.takenSt h hat
  have hlt0 : Case.index s r < (Workflow.takenSt s at_ r).s.tasks.length := by
    rw [(takenSt_frame s at_ r).2.1]; exact hlt
  have hm0 : Case.current s r = true → MoveStands (Workflow.takenSt s at_ r) (Case.index s r) :=
    takenSt_moveStands hR hT
  have hrc : ∀ entry, (reviewedHead s (completedRow s at_ r) entry r).completed ≠ 0 := fun _ => by
    rw [reviewedHead_completed]; exact hc
  unfold Workflow.afterTaken
  dsimp only [Id.run, bind, pure]
  generalize Workflow.takenSt s at_ r = X at h0 hlt0 hm0 ⊢
  by_cases hcur : (!Case.current s r) = true
  · rw [ite_eq_left hcur]
    repeat' ck_step
  · rw [ite_eq_right hcur]
    have hc1 : Case.current s r = true := cur_of hcur
    have hm := hm0 hc1
    repeat' ck_step
    all_goals first
      | exact hm
      | exact hlt0
      | exact hc
      | exact MoveStands.putRow hm (hrc _)
      | exact ⟨fun _ => hrc _, Or.inl (hrc _)⟩

/-- `CK` reads no stepping's time. -/
theorem CK.retime {x : Stepping} {a : Core.Time} (h : CK x) : CK { s := x.s, effects := x.effects, «at» := a } :=
  ⟨h.ids, h.good, h.backed, h.stands, h.merge, h.episodes, h.reserves, h.apart, h.lines, h.occupants, h.completed, h.sorted⟩

theorem ck_refuse {st : Stepping} {status : Int64} {code w : String} {a : Core.Time} (h : CK st) :
    CK { s := (refuse st status code w).1, effects := (refuse st status code w).2, «at» := a } :=
  CK.retime (CK.emit h)

theorem ck_refuseSpent {st : Stepping} {r : Report} {code w : String} {a : Core.Time} (h : CK st) :
    CK { s := (refuseSpent st r code w).1, effects := (refuseSpent st r code w).2, «at» := a } :=
  ck_refuse (CK.spend h)

theorem rolePlace_of {t : Task} {role : String} (hok : (stepAt t t.«at»).2 = true)
    (hr : (stepAt t t.«at»).1.role = role) : rolePlace t role = t.«at» := by
  have e : stepAt t t.«at» = ((stepAt t t.«at»).1, true) := by rw [← hok]
  unfold rolePlace
  rw [e]
  simp only [Id.run_bind, hr, beq_self_eq_true, Bool.and_self, ↓reduceIte, Id.run_pure]

theorem rowAt_key (rows : List Row) (id : String) (p : Int64) (role : String) :
    (rowAt rows id p role).task = id ∧ (rowAt rows id p role).place = p ∧ (rowAt rows id p role).role = role := by
  unfold rowAt
  dsimp only
  split
  · rename_i hf
    exact rowOf_key hf
  · exact ⟨rfl, rfl, rfl⟩

theorem completedRow_key (s : State) (t : Core.Time) (r : Report) :
    (completedRow s t r).task = (Case.row s r).task ∧ (completedRow s t r).place = (Case.row s r).place ∧
      (completedRow s t r).role = (Case.row s r).role := by
  unfold completedRow ratedRow
  dsimp only
  try (split <;> split <;> exact ⟨rfl, rfl, rfl⟩)

theorem at_ne_zero_of_ok {t : Task} (hok : (stepAt t t.«at»).2 = true) : t.«at» ≠ 0 := by
  intro h0
  unfold stepAt at hok
  rw [h0] at hok
  simp at hok

/-- LEGION's decisions of 2026-12-18 03:24Z (a current report is of the role of its task's step) and `sorted` (the rows
in key order): a current report's row is its task's own step row, completed at the report's time. -/
theorem reportStepStands {s : State} {at_ : Core.Time} {r : Report} (h : HoldContract s) (hat : at_ ≠ 0) :
    ReportStepStands s at_ r := by
  intro _ hc _
  have hc' := hc
  simp only [Case.current, Bool.and_eq_true, beq_iff_eq] at hc'
  obtain ⟨⟨⟨hok, hrole⟩, -⟩, -⟩ := hc'
  have hpl : Case.place s r = (Case.task s r).«at» := rolePlace_of hok hrole
  have hne : ((Case.task s r).«at» == 0) = false := by
    rw [beq_eq_false_iff_ne]; exact at_ne_zero_of_ok hok
  have hrow : Case.row s r = rowAt s.rows (Case.task s r).id (Case.task s r).«at» r.role := by
    simp only [Case.row, hpl, hne, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
  obtain ⟨k1, k2, k3⟩ := completedRow_key s at_ r
  obtain ⟨r1, r2, r3⟩ := rowAt_key s.rows (Case.task s r).id (Case.task s r).«at» r.role
  rw [hrow] at k1 k2 k3
  have hk1 : (completedRow s at_ r).task = (Case.task s r).id := k1.trans r1
  have hk2 : (completedRow s at_ r).place = (Case.task s r).«at» := k2.trans r2
  have hk3 : (completedRow s at_ r).role = (stepAt (Case.task s r) (Case.task s r).«at»).1.role :=
    k3.trans (r3.trans hrole.symm)
  have hsorted := putRow_sorted (rows := s.rows) h.sorted (completedRow s at_ r)
  have hat' := rowAt_sorted hsorted (mem_putRow_self s.rows (completedRow s at_ r))
  unfold WorkStandsDoc stepRow
  dsimp only
  rw [← hk3, ← hk2, ← hk1, hat']
  exact Or.inl (by rw [completedRow_completed]; exact hat)

theorem found_of {b : Bool} {x y : Phase} (h : ¬ ((!b) || x != y) = true) : b = true ∧ x = y := by
  cases b <;> simp_all

theorem CK.pullRequestEvent (s : State) (at_ : Core.Time) (p : PullRequestEvent) (h : HoldContract s) :
    CK { s := (Workflow.pullRequestEvent s at_ p).1, effects := (Workflow.pullRequestEvent s at_ p).2, «at» := at_ } := by
  have h0 := CK.of_contract h [] at_
  unfold Workflow.pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind]
  repeat' split
  all_goals (try simp only [Id.run_pure]); (try dsimp only)
  all_goals first
    | exact h0
    | exact CK.same h0 rfl rfl rfl rfl rfl rfl rfl rfl
    | exact CK.retime (CK.tellPullRequestAtAnotherHead (CK.same h0 rfl rfl rfl rfl rfl rfl rfl rfl))
    | exact CK.retime (CK.moveOn (CK.same h0 rfl rfl rfl rfl rfl rfl rfl rfl)
        (moveStands_of_row h rfl rfl (by assumption))
        (SettleFrame.taskIndex_bound (found_of (by assumption)).1))


/-! ## The axioms check -/

/--
info: 'Workflow.NoObsoleteHold.completedRow_completed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms completedRow_completed
/--
info: 'Workflow.NoObsoleteHold.reviewedHead_completed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms reviewedHead_completed
/--
info: 'Workflow.NoObsoleteHold.keepEvidence_frame' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms keepEvidence_frame
/--
info: 'Workflow.NoObsoleteHold.keepAttestations_frame' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms keepAttestations_frame
/--
info: 'Workflow.NoObsoleteHold.takenSt_eq' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms takenSt_eq
/--
info: 'Workflow.NoObsoleteHold.takenSt_frame' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms takenSt_frame
/--
info: 'Workflow.NoObsoleteHold.cur_of' depends on axioms: [propext]
-/
#guard_msgs in #print axioms cur_of
/--
info: 'Workflow.NoObsoleteHold.takenSt_moveStands' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms takenSt_moveStands
/--
info: 'Workflow.NoObsoleteHold.MoveStands.putRow' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms MoveStands.putRow
/--
info: 'Workflow.NoObsoleteHold.CK.takenSt' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms CK.takenSt
/--
info: 'Workflow.NoObsoleteHold.CK.afterTaken' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms CK.afterTaken
/--
info: 'Workflow.NoObsoleteHold.CK.retime' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms CK.retime
/--
info: 'Workflow.NoObsoleteHold.ck_refuse' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ck_refuse
/--
info: 'Workflow.NoObsoleteHold.ck_refuseSpent' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ck_refuseSpent
/--
info: 'Workflow.NoObsoleteHold.rolePlace_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rolePlace_of
/--
info: 'Workflow.NoObsoleteHold.rowAt_key' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rowAt_key
/--
info: 'Workflow.NoObsoleteHold.completedRow_key' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms completedRow_key
/--
info: 'Workflow.NoObsoleteHold.at_ne_zero_of_ok' depends on axioms: [propext]
-/
#guard_msgs in #print axioms at_ne_zero_of_ok
/--
info: 'Workflow.NoObsoleteHold.reportStepStands' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms reportStepStands
/--
info: 'Workflow.NoObsoleteHold.found_of' depends on axioms: [propext]
-/
#guard_msgs in #print axioms found_of
/--
info: 'Workflow.NoObsoleteHold.moveStands_of_row' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms moveStands_of_row
/--
info: 'Workflow.NoObsoleteHold.pull_move_stands' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms pull_move_stands
/--
info: 'Workflow.NoObsoleteHold.CK.pullRequestEvent' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms CK.pullRequestEvent

end Workflow.NoObsoleteHold
