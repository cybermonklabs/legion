import Cores.Workflow.NoObsoleteHoldContractEnter
import Cores.Workflow.PullRequestRules

/-!
# The loader's contract through a report and a pull request event

A report the rules refuse emits its refusal and, spent, applies its key; a taken report is `afterTaken`
(`Proofs.report_afterTaken`) then the settle of the attestations. `afterTaken` keeps `CK` where the task it moves stands
at a step whose work stands once its row is written (`ReportStepStands`). On this branch a report is taken as current
by its phase alone (`Case.current`), so `ReportStepStands` holds for every report the second exclusion leaves
(`ForeignReport` false: the report's role is the role of its task's step, `OfStep`) by the contract's `sorted`
(`reportStepStands`). A pull request event reads the implementer's row at `rolePlace t Implementer`; for every event the
exclusion leaves (`ForeignPull` false) the task it names stands at an implementer's step, so that row is the row of its
own step, and under the contract's `completed` the work there stands (`moveStands_of_row`): the move on, the move as
work on main (`applyOnMain`) and the end of the hold (`endHold`) keep the contract.
-/

namespace Workflow.NoObsoleteHold

open SettleAttest DoneOnly

set_option linter.unusedSimpArgs false

/-- The task a report moves stands at a step whose work stands once the report's row is written. -/
def ReportStepStands (s : State) (at_ : Core.Time) (r : Report) : Prop :=
  Taken s r → Case.current s r = true → (Case.task s r).state = TaskRunning →
    WorkStandsDoc { s with rows := putRow s.rows (completedRow s at_ r) } (Case.task s r)

/-- A step row carrying a commit or record is a row kept in the state, not the default row. -/
theorem stepRow_kept {s : State} {t : Task}
    (hc : (stepRow s t).commit ≠ "" ∨ (stepRow s t).record ≠ "") : stepRow s t ∈ s.rows := by
  unfold stepRow at hc ⊢
  by_cases hf : (rowOf s.rows t.id t.«at» (stepAt t t.«at»).1.role).2 = true
  · have e : rowAt s.rows t.id t.«at» (stepAt t t.«at»).1.role =
        (rowOf s.rows t.id t.«at» (stepAt t t.«at»).1.role).1 := by
      unfold rowAt
      rcases hq : rowOf s.rows t.id t.«at» (stepAt t t.«at»).1.role with ⟨row, ok⟩
      rw [hq] at hf
      cases ok
      · simp at hf
      · rfl
    rw [e]
    exact rowOf_mem hf
  · exfalso
    have e : rowAt s.rows t.id t.«at» (stepAt t t.«at»).1.role =
        { (default : Row) with task := t.id, place := t.«at», role := (stepAt t t.«at»).1.role } := by
      unfold rowAt
      rcases hq : rowOf s.rows t.id t.«at» (stepAt t t.«at»).1.role with ⟨row, ok⟩
      rw [hq] at hf
      cases ok
      · rfl
      · exact absurd rfl hf
    rw [e] at hc
    rcases hc with hc | hc <;> exact hc rfl

/-- A task whose own step row carries work stands when the loader's completion contract holds. -/
theorem moveStands_of_row {s : State} {x : Stepping} {i : Nat} (h : HoldContract s) (ht : x.s.tasks = s.tasks)
    (hr : x.s.rows = s.rows)
    (hrow : ¬ ((stepRow s (s.tasks.getD i default)).commit == "" &&
      (stepRow s (s.tasks.getD i default)).record == "") = true) :
    MoveStands x i := by
  intro _
  rw [ht]
  refine workStands_congr hr (Or.inl ?_)
  have hc : (stepRow s (s.tasks.getD i default)).commit ≠ "" ∨
      (stepRow s (s.tasks.getD i default)).record ≠ "" := by
    by_cases h1 : (stepRow s (s.tasks.getD i default)).commit = ""
    · exact Or.inr fun h2 => hrow (by rw [h1, h2]; rfl)
    · exact Or.inl h1
  exact h.completed _ (stepRow_kept hc) hc

theorem completedRow_completed (s : State) (t : Core.Time) (r : Report) : (completedRow s t r).completed = t := by
  unfold completedRow ratedRow
  dsimp only
  split <;> split <;> rfl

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

/-- A taken current report outside the foreign-row exclusion is of its task's own step. -/
theorem ofStep_of_taken_current {s : State} {r : Report} (hx : ¬ ForeignReport s r) (ht : Taken s r)
    (hc : Case.current s r = true) : OfStep (Case.task s r) r.role := by
  obtain ⟨_, _, hf, hp⟩ := ht.1.1.1
  exact Classical.byContradiction fun hn => hx ⟨hf, hp, hc, hn⟩

/-- The written row of a taken current report outside the exclusion is its task's completed step row. -/
theorem reportStepStands {s : State} {at_ : Core.Time} {r : Report} (h : HoldContract s) (hat : at_ ≠ 0)
    (hx : ¬ ForeignReport s r) : ReportStepStands s at_ r := by
  intro ht hc _
  obtain ⟨hok, hrole⟩ := ofStep_of_taken_current hx ht hc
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
  ⟨h.ids, h.good, h.backed, h.stands, h.merge, h.episodes, h.reserves, h.apart, h.lines, h.occupants, h.completed,
    h.sorted⟩

theorem ck_refuse {st : Stepping} {status : Int64} {code w : String} {a : Core.Time} (h : CK st) :
    CK { s := (refuse st status code w).1, effects := (refuse st status code w).2, «at» := a } :=
  CK.retime (CK.emit h)

theorem ck_refuseSpent {st : Stepping} {r : Report} {code w : String} {a : Core.Time} (h : CK st) :
    CK { s := (refuseSpent st r code w).1, effects := (refuseSpent st r code w).2, «at» := a } :=
  ck_refuse (CK.spend h)

theorem found_of {b : Bool} {x y : Phase} (h : ¬ ((!b) || x != y) = true) : b = true ∧ x = y := by
  cases b <;> simp_all

/-- LEGION's ruling of 2026-12-18 20:12Z: the move of a task whose work is on main, as a report's move, then its passed
head rewritten, keeps the contract (the task's passed head and its ancestry fact are no field the contract reads). -/
theorem CK.applyOnMain {st : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} (h : CK st) (hm : MoveStands st ti) (hti : ti < st.s.tasks.length) :
    CK (Workflow.applyOnMain st at' ti c n w head) := by
  have hM : CK (Workflow.moveOn { st with s.movedAt := at' } ti c n w) :=
    CK.moveOn (CK.same h rfl rfl rfl rfl rfl rfl rfl rfl) (fun hr => workStands_congr rfl (hm hr)) hti
  unfold Workflow.applyOnMain
  dsimp only
  exact CK.put hM rfl rfl rfl rfl rfl rfl rfl rfl fun hck hi => TaskW.same hck hi rfl rfl rfl rfl rfl rfl rfl rfl

/-- LEGION's rulings of 2026-12-18 16:29Z and 17:48Z: the end of a held completion's hold, its task entered again at
its place waiting for nothing, keeps the contract. -/
theorem CK.endHold {st : Stepping} {ti : Nat} {reason : String} {worked : StepRecord} (h : CK st)
    (hti : ti < st.s.tasks.length) : CK (Workflow.endHold st ti reason worked) := by
  ok_unfold [Workflow.endHold]
  repeat' ck_step
  all_goals first
    | assumption
    | exact TaskW.idle (by assumption) (by assumption) rfl rfl (Or.inl ⟨rfl, rfl⟩)
    | exact enterPre_put h hti rfl (fun _ => rfl)

/-- The move of the task a pull request event names: outside the second exclusion it stands at an implementer's step,
so the implementer's row `pullRequestEvent` reads is the task's own step row, and the work there stands where that row
holds a completion. -/
theorem pull_moveStands {s : State} {p : PullRequestEvent} (h : HoldContract s) (hx : ¬ ForeignPull s p)
    (x : Stepping) (hxt : x.s.tasks = s.tasks) (hxr : x.s.rows = s.rows) (ho : ¬ (!p.own) = true)
    (hf : ¬ ((!(taskIndex s.tasks p.task).2) ||
      standing (s.tasks.getD (taskIndex s.tasks p.task).1 default) != Implementing) = true)
    (hr : ¬ ((rowAt s.rows (s.tasks.getD (taskIndex s.tasks p.task).1 default).id
        (rolePlace (s.tasks.getD (taskIndex s.tasks p.task).1 default) Implementer) Implementer).commit == "" &&
      (rowAt s.rows (s.tasks.getD (taskIndex s.tasks p.task).1 default).id
        (rolePlace (s.tasks.getD (taskIndex s.tasks p.task).1 default) Implementer) Implementer).record == "") =
        true) :
    MoveStands x (taskIndex s.tasks p.task).1 := by
  have hown : p.own = true := cur_of ho
  obtain ⟨hfd, himp⟩ := found_of hf
  have hof : OfStep (s.tasks.getD (taskIndex s.tasks p.task).1 default) Implementer := by
    exact Classical.byContradiction fun hn => hx ⟨hown, hfd, himp, hn⟩
  have hpl := rolePlace_of hof.1 hof.2
  have hrow : stepRow s (s.tasks.getD (taskIndex s.tasks p.task).1 default) =
      rowAt s.rows (s.tasks.getD (taskIndex s.tasks p.task).1 default).id
        (rolePlace (s.tasks.getD (taskIndex s.tasks p.task).1 default) Implementer) Implementer := by
    unfold stepRow
    rw [hof.2, hpl]
  refine moveStands_of_row h hxt hxr ?_
  rw [hrow]
  exact hr

-- Each branch of the event is closed by the lemma of its own function; a failing alternative is tried at reducible
-- transparency, so it fails without unfolding another branch's function. The unfolding of `pullRequestEvent` needs the
-- room the copy's other proofs over it take (`StartRunFrame.pullRequestEvent_runsKept`, `C5.good_pullRequestEvent`).
set_option maxHeartbeats 1000000 in
/-- A pull request event the second exclusion leaves keeps the loader's contract. -/
theorem CK.pullRequestEvent (s : State) (at_ : Core.Time) (p : PullRequestEvent) (h : HoldContract s)
    (hx : ¬ ForeignPull s p) :
    CK { s := (Workflow.pullRequestEvent s at_ p).1, effects := (Workflow.pullRequestEvent s at_ p).2,
         «at» := at_ } := by
  have h0 := CK.of_contract h [] at_
  have hmove := pull_moveStands h hx
  unfold Workflow.pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind]
  repeat' split
  all_goals (try simp only [Id.run_pure]); (try dsimp only)
  all_goals first
    | with_reducible exact h0
    | with_reducible exact CK.same h0 rfl rfl rfl rfl rfl rfl rfl rfl
    | with_reducible exact CK.retime (CK.tellPullRequestAtAnotherHead (CK.same h0 rfl rfl rfl rfl rfl rfl rfl rfl))
    | with_reducible exact CK.retime (CK.moveOn (CK.same h0 rfl rfl rfl rfl rfl rfl rfl rfl)
        (hmove _ rfl rfl (by assumption) (by assumption) (by assumption))
        (SettleFrame.taskIndex_bound (found_of (by assumption)).1))
    | with_reducible exact CK.retime (CK.applyOnMain (CK.same h0 rfl rfl rfl rfl rfl rfl rfl rfl)
        (hmove _ rfl rfl (by assumption) (by assumption) (by assumption))
        (SettleFrame.taskIndex_bound (found_of (by assumption)).1))
    | with_reducible exact CK.retime (CK.endHold (CK.same h0 rfl rfl rfl rfl rfl rfl rfl rfl)
        (SettleFrame.taskIndex_bound (found_of (by assumption)).1))
    | exact h0
    | exact CK.same h0 rfl rfl rfl rfl rfl rfl rfl rfl
    | exact CK.retime (CK.tellPullRequestAtAnotherHead (CK.same h0 rfl rfl rfl rfl rfl rfl rfl rfl))
    | exact CK.retime (CK.moveOn (CK.same h0 rfl rfl rfl rfl rfl rfl rfl rfl)
        (hmove _ rfl rfl (by assumption) (by assumption) (by assumption))
        (SettleFrame.taskIndex_bound (found_of (by assumption)).1))
    | exact CK.retime (CK.applyOnMain (CK.same h0 rfl rfl rfl rfl rfl rfl rfl rfl)
        (hmove _ rfl rfl (by assumption) (by assumption) (by assumption))
        (SettleFrame.taskIndex_bound (found_of (by assumption)).1))
    | exact CK.retime (CK.endHold (CK.same h0 rfl rfl rfl rfl rfl rfl rfl rfl)
        (SettleFrame.taskIndex_bound (found_of (by assumption)).1))

/-- info: 'Workflow.NoObsoleteHold.completedRow_completed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms completedRow_completed
/-- info: 'Workflow.NoObsoleteHold.rolePlace_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rolePlace_of
/-- info: 'Workflow.NoObsoleteHold.rowAt_key' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rowAt_key
/-- info: 'Workflow.NoObsoleteHold.stepRow_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stepRow_kept
/-- info: 'Workflow.NoObsoleteHold.moveStands_of_row' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveStands_of_row
/-- info: 'Workflow.NoObsoleteHold.completedRow_key' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms completedRow_key
/-- info: 'Workflow.NoObsoleteHold.at_ne_zero_of_ok' depends on axioms: [propext] -/
#guard_msgs in #print axioms at_ne_zero_of_ok
/-- info: 'Workflow.NoObsoleteHold.ofStep_of_taken_current' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ofStep_of_taken_current
/-- info: 'Workflow.NoObsoleteHold.reportStepStands' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reportStepStands
/-- info: 'Workflow.NoObsoleteHold.reviewedHead_completed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reviewedHead_completed
/-- info: 'Workflow.NoObsoleteHold.keepEvidence_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms keepEvidence_frame
/-- info: 'Workflow.NoObsoleteHold.keepAttestations_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms keepAttestations_frame
/-- info: 'Workflow.NoObsoleteHold.takenSt_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms takenSt_eq
/-- info: 'Workflow.NoObsoleteHold.takenSt_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms takenSt_frame
/-- info: 'Workflow.NoObsoleteHold.cur_of' depends on axioms: [propext] -/
#guard_msgs in #print axioms cur_of
/-- info: 'Workflow.NoObsoleteHold.takenSt_moveStands' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms takenSt_moveStands
/-- info: 'Workflow.NoObsoleteHold.MoveStands.putRow' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms MoveStands.putRow
/-- info: 'Workflow.NoObsoleteHold.CK.takenSt' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.takenSt
/-- info: 'Workflow.NoObsoleteHold.CK.afterTaken' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.afterTaken
/-- info: 'Workflow.NoObsoleteHold.CK.retime' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.retime
/-- info: 'Workflow.NoObsoleteHold.ck_refuse' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ck_refuse
/-- info: 'Workflow.NoObsoleteHold.ck_refuseSpent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ck_refuseSpent
/-- info: 'Workflow.NoObsoleteHold.found_of' depends on axioms: [propext] -/
#guard_msgs in #print axioms found_of
/-- info: 'Workflow.NoObsoleteHold.CK.applyOnMain' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.applyOnMain
/-- info: 'Workflow.NoObsoleteHold.CK.endHold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.endHold
/-- info: 'Workflow.NoObsoleteHold.pull_moveStands' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pull_moveStands
/-- info: 'Workflow.NoObsoleteHold.CK.pullRequestEvent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms CK.pullRequestEvent

end Workflow.NoObsoleteHold
