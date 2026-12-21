import Cores.Workflow.MergedNeverBackStep
import Cores.Workflow.DoneOnly
import Cores.Workflow.MergedFailureFrames

/-!
# MergedFailureReads: what `report` reads and writes of a failure that names only work on main (INFRA-6532)

The base of `MergedFailureStandsStep`, which proves `MergedNeverBack.MergedFailureStands` over the copy's `step`.

- The rows and the evidence sorted and unique by key (`SortedUniqueRows`, `SortedUniqueEvidence`): `putRow` and
  `putAttestation` keep them so, and `rowAt` and `evidenceOf` read back what was written (`rowAt_putRow_self`,
  `evidenceOf_of_mem`, `evidenceOf_put_ne`).
- The failure `report` reads is the statement's (`reportedFailureNames_eq`, `names_on`, `mergedOf_eq`): where every
  task it names is on main it is `MergedFailed`, so `report` records the defects and moves the task on from there
  (`merged_goes_on`, `Proofs.clause_merged`'s case), then settles (`report_eq`, over `preSettle`).
-/

namespace Workflow
namespace MergedFailureReads

open MergedNeverBack

/-! ## Rows and evidence sorted and unique by key -/

/-- The rows' key order (`putRow`'s comparator). -/
def rowCmp (a b : Row) : Ordering :=
  (compare a.task b.task).then ((compare a.place b.place).then (compare a.role b.role))

def RowLt (a b : Row) : Prop :=
  a.task < b.task ∨ a.task = b.task ∧ (a.place < b.place ∨ a.place = b.place ∧ a.role < b.role)

theorem rowCmp_lt (a b : Row) : rowCmp a b = .lt ↔ RowLt a b := by
  unfold rowCmp RowLt
  simp only [Ordering.then_eq_lt, Std.compare_eq_lt, Std.compare_eq_iff_eq, string_compare_lt]

theorem RowLt.trans {a b c : Row} (h1 : RowLt a b) (h2 : RowLt b c) : RowLt a c := by
  unfold RowLt at *
  rcases h1 with h1 | ⟨e1, h1 | ⟨t1, h1⟩⟩ <;> rcases h2 with h2 | ⟨e2, h2 | ⟨t2, h2⟩⟩
  · exact Or.inl (String.lt_trans h1 h2)
  · exact Or.inl (e2 ▸ h1)
  · exact Or.inl (e2 ▸ h1)
  · exact Or.inl (e1 ▸ h2)
  · exact Or.inr ⟨e1.trans e2, Or.inl (Int64.lt_trans h1 h2)⟩
  · exact Or.inr ⟨e1.trans e2, Or.inl (t2 ▸ h1)⟩
  · exact Or.inl (e1 ▸ h2)
  · exact Or.inr ⟨e1.trans e2, Or.inl (t1 ▸ h2)⟩
  · exact Or.inr ⟨e1.trans e2, Or.inr ⟨t1.trans t2, String.lt_trans h1 h2⟩⟩

theorem RowLt.irrefl_key {a b : Row} (h : RowLt a b) (h1 : a.task = b.task) (h2 : a.place = b.place)
    (h3 : a.role = b.role) : False := by
  unfold RowLt at h
  rw [h1, h2, h3] at h
  rcases h with h | ⟨-, h | ⟨-, h⟩⟩
  · exact String.lt_irrefl _ h
  · exact Int64.lt_irrefl h
  · exact String.lt_irrefl _ h

/-- Rows sorted and unique by key, as `SortedUniqueRows` reads them. -/
abbrev RowsSorted (rows : List Row) : Prop := rows.Pairwise fun a b => rowCmp a b = .lt

theorem sorted_putRow {rows : List Row} (h : RowsSorted rows) (row : Row) : RowsSorted (putRow rows row) := by
  unfold putRow
  refine put_pairwise (R := fun a b => rowCmp a b = .lt) (fun a b => Iff.rfl)
    (fun a b c h1 h2 => (rowCmp_lt a c).2 (((rowCmp_lt a b).1 h1).trans ((rowCmp_lt b c).1 h2))) ?_ ?_ h row
  · intro a b hlt hne
    have hgt : rowCmp a b = .gt := by
      revert hlt hne
      show rowCmp a b ≠ .lt → rowCmp a b ≠ .eq → rowCmp a b = .gt
      cases rowCmp a b <;> simp
    unfold rowCmp at hgt
    simp only [Ordering.then_eq_gt, Std.compare_eq_gt, Std.compare_eq_iff_eq, string_compare_gt] at hgt
    refine (rowCmp_lt b a).2 ?_
    unfold RowLt
    rcases hgt with h | ⟨e1, h | ⟨e2, h⟩⟩
    · exact Or.inl h
    · exact Or.inr ⟨e1.symm, Or.inl h⟩
    · exact Or.inr ⟨e1.symm, Or.inr ⟨e2.symm, h⟩⟩
  · intro a b h c
    change rowCmp a b = .eq at h
    unfold rowCmp at h
    simp only [Ordering.then_eq_eq, Std.compare_eq_iff_eq] at h
    obtain ⟨h1, h2, h3⟩ := h
    refine ⟨fun hc => ?_, fun hc => ?_⟩
    · rw [rowCmp_lt] at hc ⊢; unfold RowLt at hc ⊢; rw [← h1, ← h2, ← h3]; exact hc
    · rw [rowCmp_lt] at hc ⊢; unfold RowLt at hc ⊢; rw [← h1, ← h2, ← h3]; exact hc

/-- In rows sorted and unique by key, `rowOf` finds a row of the list at its key. -/
theorem rowOf_of_mem : ∀ {l : List Row}, RowsSorted l → ∀ {x : Row}, x ∈ l →
    rowOf l x.task x.place x.role = (x, true)
  | [], _, _, hx => absurd hx List.not_mem_nil
  | y :: l, hp, x, hx => by
    rw [rowOf_cons]
    by_cases hk : (y.task == x.task && y.place == x.place && y.role == x.role) = true
    · rw [if_pos hk]
      simp only [Bool.and_eq_true, beq_iff_eq] at hk
      obtain ⟨⟨h1, h2⟩, h3⟩ := hk
      rcases List.mem_cons.1 hx with rfl | hx'
      · rfl
      · exact absurd ((rowCmp_lt y x).1 ((List.pairwise_cons.1 hp).1 x hx')) (fun h => h.irrefl_key h1 h2 h3)
    · rw [if_neg hk]
      have hx' : x ∈ l := by
        rcases List.mem_cons.1 hx with rfl | hx'
        · exact absurd (by simp) hk
        · exact hx'
      exact rowOf_of_mem (List.pairwise_cons.1 hp).2 hx'

theorem rowAt_of_mem {l : List Row} (hp : RowsSorted l) {x : Row} (hx : x ∈ l) : rowAt l x.task x.place x.role = x := by
  unfold rowAt
  rw [rowOf_of_mem hp hx]
  rfl

theorem rowAt_putRow_self {rows : List Row} (h : RowsSorted rows) (row : Row) :
    rowAt (putRow rows row) row.task row.place row.role = row :=
  rowAt_of_mem (sorted_putRow h row) (mem_put_self _ _ _)

/-- The evidence's key order (`putAttestation`'s comparator). -/
def evCmp (a b : Attestation) : Ordering :=
  (compare a.task b.task).then ((compare a.attester b.attester).then (compare a.position b.position))

def EvLt (a b : Attestation) : Prop :=
  a.task < b.task ∨ a.task = b.task ∧ (a.attester < b.attester ∨ a.attester = b.attester ∧ a.position < b.position)

theorem evCmp_lt (a b : Attestation) : evCmp a b = .lt ↔ EvLt a b := by
  unfold evCmp EvLt
  simp only [Ordering.then_eq_lt, Std.compare_eq_lt, Std.compare_eq_iff_eq, string_compare_lt]

theorem EvLt.trans {a b c : Attestation} (h1 : EvLt a b) (h2 : EvLt b c) : EvLt a c := by
  unfold EvLt at *
  rcases h1 with h1 | ⟨e1, h1 | ⟨t1, h1⟩⟩ <;> rcases h2 with h2 | ⟨e2, h2 | ⟨t2, h2⟩⟩
  · exact Or.inl (String.lt_trans h1 h2)
  · exact Or.inl (e2 ▸ h1)
  · exact Or.inl (e2 ▸ h1)
  · exact Or.inl (e1 ▸ h2)
  · exact Or.inr ⟨e1.trans e2, Or.inl (String.lt_trans h1 h2)⟩
  · exact Or.inr ⟨e1.trans e2, Or.inl (t2 ▸ h1)⟩
  · exact Or.inl (e1 ▸ h2)
  · exact Or.inr ⟨e1.trans e2, Or.inl (t1 ▸ h2)⟩
  · exact Or.inr ⟨e1.trans e2, Or.inr ⟨t1.trans t2, Int64.lt_trans h1 h2⟩⟩

theorem EvLt.irrefl_key {a b : Attestation} (h : EvLt a b) (h1 : a.task = b.task) (h2 : a.attester = b.attester)
    (h3 : a.position = b.position) : False := by
  unfold EvLt at h
  rw [h1, h2, h3] at h
  rcases h with h | ⟨-, h | ⟨-, h⟩⟩
  · exact String.lt_irrefl _ h
  · exact String.lt_irrefl _ h
  · exact Int64.lt_irrefl h

abbrev EvSorted (ev : List Attestation) : Prop := ev.Pairwise fun a b => evCmp a b = .lt

theorem sorted_putEv {ev : List Attestation} (h : EvSorted ev) (a : Attestation) :
    EvSorted (put ev a fun x y =>
      (compare x.task y.task).then <| (compare x.attester y.attester).then (compare x.position y.position)) := by
  refine put_pairwise (R := fun a b => evCmp a b = .lt) (fun a b => Iff.rfl)
    (fun a b c h1 h2 => (evCmp_lt a c).2 (((evCmp_lt a b).1 h1).trans ((evCmp_lt b c).1 h2))) ?_ ?_ h a
  · intro a b hlt hne
    have hgt : evCmp a b = .gt := by
      revert hlt hne
      show evCmp a b ≠ .lt → evCmp a b ≠ .eq → evCmp a b = .gt
      cases evCmp a b <;> simp
    unfold evCmp at hgt
    simp only [Ordering.then_eq_gt, Std.compare_eq_gt, Std.compare_eq_iff_eq, string_compare_gt] at hgt
    refine (evCmp_lt b a).2 ?_
    unfold EvLt
    rcases hgt with h | ⟨e1, h | ⟨e2, h⟩⟩
    · exact Or.inl h
    · exact Or.inr ⟨e1.symm, Or.inl h⟩
    · exact Or.inr ⟨e1.symm, Or.inr ⟨e2.symm, h⟩⟩
  · intro a b h c
    change evCmp a b = .eq at h
    unfold evCmp at h
    simp only [Ordering.then_eq_eq, Std.compare_eq_iff_eq] at h
    obtain ⟨h1, h2, h3⟩ := h
    refine ⟨fun hc => ?_, fun hc => ?_⟩
    · rw [evCmp_lt] at hc ⊢; unfold EvLt at hc ⊢; rw [← h1, ← h2, ← h3]; exact hc
    · rw [evCmp_lt] at hc ⊢; unfold EvLt at hc ⊢; rw [← h1, ← h2, ← h3]; exact hc

theorem sorted_putAttestation {ev : List Attestation} (h : EvSorted ev) (a : Attestation) :
    EvSorted (putAttestation ev a) := by
  unfold putAttestation
  dsimp only
  split
  · exact h
  · exact sorted_putEv h a

theorem evidenceOf_cons (x : Attestation) (ev : List Attestation) (task attester : String) (position : Int64) :
    evidenceOf (x :: ev) task attester position =
      if (x.task == task && x.attester == attester && x.position == position) = true then (x, true)
      else evidenceOf ev task attester position := by
  unfold evidenceOf
  simp only [List.forIn_cons]
  split <;> rfl

/-- In evidence sorted and unique by key, `evidenceOf` finds an attestation of the list at its key. -/
theorem evidenceOf_of_mem : ∀ {l : List Attestation}, EvSorted l → ∀ {x : Attestation}, x ∈ l →
    evidenceOf l x.task x.attester x.position = (x, true)
  | [], _, _, hx => absurd hx List.not_mem_nil
  | y :: l, hp, x, hx => by
    rw [evidenceOf_cons]
    by_cases hk : (y.task == x.task && y.attester == x.attester && y.position == x.position) = true
    · rw [if_pos hk]
      simp only [Bool.and_eq_true, beq_iff_eq] at hk
      obtain ⟨⟨h1, h2⟩, h3⟩ := hk
      rcases List.mem_cons.1 hx with rfl | hx'
      · rfl
      · exact absurd ((evCmp_lt y x).1 ((List.pairwise_cons.1 hp).1 x hx')) (fun h => h.irrefl_key h1 h2 h3)
    · rw [if_neg hk]
      have hx' : x ∈ l := by
        rcases List.mem_cons.1 hx with rfl | hx'
        · exact absurd (by simp) hk
        · exact hx'
      exact evidenceOf_of_mem (List.pairwise_cons.1 hp).2 hx'

/-- A write at an index whose old and new values the filter drops keeps the filter. -/
theorem filter_set_drop {α : Type} (p : α → Bool) :
    ∀ (l : List α) (i : Nat) (v : α) (hi : i < l.length), p v = false → p l[i] = false →
      (l.set i v).filter p = l.filter p
  | [], _, _, hi, _, _ => absurd hi (Nat.not_lt_zero _)
  | y :: l, 0, v, _, hv, hy => by
    simp only [List.getElem_cons_zero] at hy
    simp only [List.set_cons_zero, List.filter_cons, hv, hy, Bool.false_eq_true, ↓reduceIte]
  | y :: l, i + 1, v, hi, hv, hy => by
    simp only [List.getElem_cons_succ] at hy
    simp only [List.length_cons] at hi
    simp only [List.set_cons_succ, List.filter_cons]
    rw [filter_set_drop p l i v (by omega) hv hy]

/-- `evidenceOf` reads only the evidence of its key. -/
theorem evidenceOf_filter (task attester : String) (position : Int64) : ∀ l : List Attestation,
    evidenceOf l task attester position =
      evidenceOf (l.filter (fun x => x.task == task && x.attester == attester && x.position == position))
        task attester position
  | [] => rfl
  | x :: l => by
    rw [evidenceOf_cons, List.filter_cons]
    by_cases hx : (x.task == task && x.attester == attester && x.position == position) = true
    · rw [if_pos hx, if_pos hx, evidenceOf_cons, if_pos hx]
    · rw [if_neg hx, if_neg hx]
      exact evidenceOf_filter task attester position l

/-- `put` writes only at the key of the value it puts: every other key's first match stays. -/
theorem evidenceOf_put_ne (ev : List Attestation) (a : Attestation) {task attester : String}
    {position : Int64} (hne : ¬ (a.task = task ∧ a.attester = attester ∧ a.position = position)) :
    evidenceOf (put ev a fun x y =>
      (compare x.task y.task).then <| (compare x.attester y.attester).then (compare x.position y.position))
      task attester position = evidenceOf ev task attester position := by
  rw [evidenceOf_filter task attester position (put ev a _), evidenceOf_filter task attester position ev]
  congr 1
  have hb := @binarySearchFunc_found _ _ _ ev a (fun x y =>
      (compare x.task y.task).then <| (compare x.attester y.attester).then (compare x.position y.position))
  have hna : (a.task == task && a.attester == attester && a.position == position) = false := by
    simpa [Bool.and_eq_true, beq_iff_eq] using hne
  unfold put
  rcases hbs : binarySearchFunc ev a (fun x y =>
      (compare x.task y.task).then <| (compare x.attester y.attester).then (compare x.position y.position)) with
    ⟨i, found⟩
  rw [hbs] at hb
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.filter_append, List.filter_cons, hna]
    rw [← List.filter_append, List.take_append_drop]
  · simp only [↓reduceIte]
    obtain ⟨hi, he⟩ := hb rfl
    simp only [Ordering.then_eq_eq, Std.compare_eq_iff_eq] at he
    obtain ⟨e1, e2, e3⟩ := he
    have hold : ((ev.getD i default).task == task && (ev.getD i default).attester == attester &&
        (ev.getD i default).position == position) = false := by
      rw [e1, e2, e3]; exact hna
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some] at hold
    exact filter_set_drop _ ev i a hi hna hold

/-! ## The failure `report` reads -/

/-- `namedFailed` reads of the completion only its verdict, role, failed tasks and decision. -/
theorem namedFailed_fields (X : State) (T : Task) {a b : Row} (h1 : a.verdict = b.verdict) (h2 : a.role = b.role)
    (h3 : a.failedTasks = b.failedTasks) (h4 : a.decision.state = b.decision.state) :
    namedFailed X T a = namedFailed X T b := by
  unfold namedFailed rowSendsBack reportFails
  simp only [h1, h2, h3, h4]

theorem getD_map_eq {α β : Type} [Inhabited α] (f : α → β) (l : List α) (i : Nat) :
    f (l.getD i default) = (l.map f).getD i (f default) := by
  rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD, List.getElem?_map]
  cases l[i]? <;> rfl

/-- `taskOf` on two lists of one ids reads one value of every field the lists agree on. -/
theorem taskOf_map {β : Type} (f : Task → β) {a b : List Task} (hids : a.map (·.id) = b.map (·.id))
    (hf : a.map f = b.map f) (id : String) : f (taskOf a id).1 = f (taskOf b id).1 := by
  unfold taskOf
  rw [SettleAttest.taskIndex_ids hids id]
  rcases taskIndex b id with ⟨i, ok⟩
  cases ok
  · rfl
  · show f (a.getD i default) = f (b.getD i default)
    rw [getD_map_eq f a, getD_map_eq f b, hf]

/-- `onMainFailure` reads of the state only each task's id and whether its work is on main. -/
theorem onMainFailure_state {X Y : State} (hids : X.tasks.map (·.id) = Y.tasks.map (·.id))
    (hm : X.tasks.map onMain = Y.tasks.map onMain) (ids : List String) :
    onMainFailure X ids = onMainFailure Y ids := by
  unfold onMainFailure
  simp only [taskOf_map onMain hids hm]

/-- `namedFailed` reads of the state only whether it attests, the tasks' shapes, and whether each task's work is on
main: whether GitHub decides the step (`githubDecides`, INFRA-3570 spec v135, "A review round"). -/
theorem namedFailed_state {X Y : State} (ha : X.attests = Y.attests)
    (hsh : X.tasks.map DoneOnly.shape = Y.tasks.map DoneOnly.shape) (hm : X.tasks.map onMain = Y.tasks.map onMain)
    (T : Task) (row : Row) :
    namedFailed X T row = namedFailed Y T row := by
  have hids : X.tasks.map (·.id) = Y.tasks.map (·.id) := by
    have := congrArg (List.map Prod.fst) hsh
    simpa [List.map_map, Function.comp_def, DoneOnly.shape] using this
  have hg : ∀ ids, githubDecides X T ids = githubDecides Y T ids := fun ids => by
    unfold githubDecides
    rw [onMainFailure_state hids hm]
  unfold namedFailed rowSendsBack reportFails verdictOf
  rw [DoneOnly.attestedInputs_shape ha hsh rfl]
  simp only [hg]

/-- A write at one index of a value `f` reads as the old one's keeps the list's image under `f`. -/
theorem map_set_same {α β : Type} [Inhabited α] (f : α → β) :
    ∀ (l : List α) (i : Nat) (x : α), f x = f (l.getD i default) → (l.set i x).map f = l.map f
  | [], _, _, _ => rfl
  | a :: l, 0, x, h => by
    simp only [List.set_cons_zero, List.map_cons, List.getD_cons_zero] at h ⊢
    rw [h]
  | a :: l, i + 1, x, h => by
    simp only [List.set_cons_succ, List.map_cons, List.getD_cons_succ] at h ⊢
    rw [map_set_same f l i x h]

section
variable {s : State} {t : Core.Time} {r : Report}

/-- The read joins only the reporting task's joined head and inputs. -/
theorem joinedTasks_map {β : Type} (f : Task → β)
    (hf : ∀ u : Task, ∀ h : String, ∀ ins : List Input, f { u with joinedHead := h, joinedInputs := ins } = f u) :
    (joinedTasks s r).map f = s.tasks.map f := by
  unfold joinedTasks
  split
  · rfl
  · exact map_set_same f _ _ _ (hf _ _ _)

/-- The state a failing report's failure is read on keeps what `namedFailed` and `onMainFailure` read. -/
theorem takenSt_reads (hc : Case.current s r = true) (hst : (Case.stands s r == StepPhase) = false ∨ s.attests = true) :
    (takenSt s t r).s.attests = s.attests ∧ (takenSt s t r).s.tasks.map DoneOnly.shape = s.tasks.map DoneOnly.shape ∧
    (takenSt s t r).s.tasks.map (·.id) = s.tasks.map (·.id) ∧
    (takenSt s t r).s.tasks.map onMain = s.tasks.map onMain := by
  cases ha : s.attests
  · have hst' : (Case.stands s r == StepPhase) = false := by
      rcases hst with h | h
      · exact h
      · rw [ha] at h; exact absurd h (by decide)
    rw [takenSt_off ha hst']
    exact ⟨ha, rfl, rfl, rfl⟩
  · obtain ⟨ev, hE⟩ := takenSt_state (t := t) hc ha
    rw [hE]
    refine ⟨ha, joinedTasks_map _ (fun _ _ _ => rfl), joinedTasks_map _ (fun _ _ _ => rfl),
      joinedTasks_map _ (fun _ _ _ => rfl)⟩

theorem stepTaken_reads (hc : Case.current s r = true) :
    (stepTaken s t r).s.attests = s.attests ∧ (stepTaken s t r).s.tasks.map DoneOnly.shape = s.tasks.map DoneOnly.shape ∧
    (stepTaken s t r).s.tasks.map (·.id) = s.tasks.map (·.id) ∧
    (stepTaken s t r).s.tasks.map onMain = s.tasks.map onMain := by
  cases ha : s.attests
  · rw [stepTaken_off ha hc]
    exact ⟨ha, rfl, rfl, rfl⟩
  · have h := takenSt_reads (t := t) hc (Or.inr ha)
    have e : (stepTaken s t r).s.attests = (takenSt s t r).s.attests ∧
        (stepTaken s t r).s.tasks = (takenSt s t r).s.tasks := by
      unfold stepTaken
      split <;> exact ⟨rfl, rfl⟩
    rw [e.1, e.2]
    rw [ha] at h
    exact h

/-- What `recordMergedDefects` answers: whether the failure it reads names only work on main. -/
theorem recordMergedDefects_fst (st : Stepping) (T : Task) (row : Row) (r : Report) :
    (recordMergedDefects st T row r).1 = onMainFailure st.s (namedFailed st.s T row) := by
  unfold recordMergedDefects
  dsimp only

theorem completedRow_namedFields :
    (completedRow s t r).verdict = (reportedFailureRow s r).verdict ∧
    (completedRow s t r).role = (reportedFailureRow s r).role ∧
    (completedRow s t r).failedTasks = (reportedFailureRow s r).failedTasks ∧
    (completedRow s t r).decision.state = (reportedFailureRow s r).decision.state := by
  unfold completedRow ratedRow reportedFailureRow
  split <;> (dsimp only; split <;> exact ⟨rfl, rfl, rfl, rfl⟩)

/-- The failure a report reads, where it reads one (`ReadsFailure`), is `namedFailed` of its completion. -/
theorem reportedFailureNames_eq (hR : ReadsFailure s r) :
    reportedFailureNames s r = namedFailed s (Case.task s r) (reportedFailureRow s r) := by
  have hcond : ((Case.stands s r == Testing || Case.stands s r == StepPhase) && r.verdict == VerdictFail ||
      Case.stands s r == Reviewing) = true := by
    rcases hR with ⟨hT | hT, hf⟩ | hV
    · simp [hT, hf]
    · simp [hT, hf]
    · simp [hV]
  unfold reportedFailureNames
  rw [if_pos hcond]

/-- A report whose failure names a task reads a failure. -/
theorem readsFailure_of (hn : reportedFailureNames s r ≠ []) : ReadsFailure s r := by
  unfold reportedFailureNames at hn
  split at hn
  · rename_i hcond
    unfold ReadsFailure
    simpa [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] using hcond
  · exact absurd rfl hn

/-- The failure read on a state that keeps what `namedFailed` reads, of the completed row, is the statement's. -/
theorem names_on (hR : ReadsFailure s r) {X : State} (ha : X.attests = s.attests)
    (hsh : X.tasks.map DoneOnly.shape = s.tasks.map DoneOnly.shape) (hm : X.tasks.map onMain = s.tasks.map onMain) :
    namedFailed X (Case.task s r) (completedRow s t r) = reportedFailureNames s r := by
  obtain ⟨f1, f2, f3, f4⟩ := completedRow_namedFields (s := s) (t := t) (r := r)
  rw [namedFailed_fields X _ f1 f2 f3 f4, namedFailed_state ha hsh hm, reportedFailureNames_eq hR]

/-- Whether `report` reads a failure of work on main alone (`mergedOf`) is whether the statement's names are all on
main. -/
theorem mergedOf_eq (hc : Case.current s r = true) (hR : ReadsFailure s r) :
    mergedOf s t r = onMainFailure s (reportedFailureNames s r) := by
  by_cases hV : (Case.stands s r == Reviewing) = true
  · have hst : (Case.stands s r == StepPhase) = false := by
      have : Case.stands s r = Reviewing := by simpa using hV
      rw [this]; decide
    obtain ⟨a1, a2, a3, a4⟩ := takenSt_reads (t := t) hc (Or.inl hst)
    -- The review's record writes the rows alone, which the failure's reading does not read.
    have b1 : (reviewTaken s t r).s.attests = s.attests := a1
    have b2 : (reviewTaken s t r).s.tasks.map DoneOnly.shape = s.tasks.map DoneOnly.shape := a2
    have b3 : (reviewTaken s t r).s.tasks.map (·.id) = s.tasks.map (·.id) := a3
    have b4 : (reviewTaken s t r).s.tasks.map onMain = s.tasks.map onMain := a4
    simp only [mergedOf, hV, ↓reduceIte]
    unfold reviewSt
    rw [recordMergedDefects_fst, names_on hR b1 b2 b4, onMainFailure_state b3 b4]
  · simp only [mergedOf, hV, Bool.false_eq_true, ↓reduceIte]
    obtain ⟨a1, a2, a3, a4⟩ := stepTaken_reads (t := t) hc
    unfold testFailSt
    rw [recordMergedDefects_fst, names_on hR a1 a2 a4, onMainFailure_state a3 a4]

/-- A current report whose failure names tasks, all on main, reads a failure that goes on (`MergedFailed`). -/
theorem mergedFailed_of (hc : Case.current s r = true) (hn : reportedFailureNames s r ≠ [])
    (hall : ∀ id ∈ reportedFailureNames s r, onMain (taskOf s.tasks id).1 = true) : MergedFailed s t r := by
  have hR := readsFailure_of hn
  refine ⟨hR, ?_⟩
  rw [mergedOf_eq hc hR]
  unfold onMainFailure
  simp only [Bool.and_eq_true, Bool.not_eq_true', List.isEmpty_eq_false_iff, List.all_eq_true]
  exact ⟨hn, hall⟩

theorem not_lateReviewed (hl : Case.late s r = false) : ¬ LateReviewed s r := by
  rintro ⟨hc, h⟩
  have hc' : Case.current s r = true := hc
  have : Case.late s r = true := by
    show (Case.current s r && lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r) = true
    rw [hc', h]; rfl
  rw [this] at hl
  exact Bool.noConfusion hl

/-- `Proofs.clause_merged`'s case where the report is no late review: the answer settles from the failure's defects
and the task's move on. -/
theorem merged_goes_on (hv : Workflow.Valid s r) (hl : Case.late s r = false) (hm : MergedFailed s t r) :
    MergedGoesOn s t r (report s t r) := by
  have hc : Case.current s r = true := hv.2
  have hlr : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := by
    cases h' : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r
    · rfl
    · exact absurd ⟨hv.2, h'⟩ (not_lateReviewed hl)
  obtain ⟨hR, hmg⟩ := hm
  refine ⟨failureSt_same hv hR, afterTaken s t r, by rw [report_afterTaken hv.1]; rfl, ?_⟩
  rcases hR with ⟨hT, hf⟩ | hV
  · have hnR : (Case.stands s r == Reviewing) = false := by rcases hT with h | h <;> rw [h] <;> decide
    have ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = true := by
      rcases hT with h | h <;> rw [stands_beq h, stands_beq h] <;> decide
    have hpl : (Case.stands s r == Planning || Case.stands s r == Retro) = false := by
      rcases hT with h | h <;> rw [stands_beq h, stands_beq h] <;> decide
    have hi : (Case.stands s r == Implementing) = false := by
      rcases hT with h | h <;> rw [stands_beq h] <;> decide
    have hp' : (r.verdict == VerdictPass) = false := by rw [hf]; decide
    have hf' : (r.verdict == VerdictFail) = true := by rw [hf]; rfl
    have h1 : (testFailSt s t r).1 = true := by simpa [mergedOf, hnR] using hmg
    rw [afterTaken_testing hc hlr hpl hi ht]
    simp only [hp', hf', h1, Bool.false_eq_true, ↓reduceIte, failureSt, hnR]
    rfl
  · have hRb : (Case.stands s r == Reviewing) = true := by rw [hV]; decide
    have h1 : (reviewSt s t r).1 = true := by simpa [mergedOf, hRb] using hmg
    rw [afterTaken_reviewing hc hlr (by rw [stands_beq hV, stands_beq hV]; decide) (by rw [stands_beq hV]; decide)
      (by rw [stands_beq hV, stands_beq hV]; decide) (by rw [stands_beq hV]; decide)]
    simp only [h1, ↓reduceIte, failureSt, hRb]
    rfl

end

/-! ## The report's steppings, under `MergedFailureStands`' premises -/

/-- `MergedFailureStands`' premises for the report `r` of `s`: the rows' contract, taken, current, no late review,
the loader's sorted, unique rows and evidence, and a failure that names tasks, each on main. -/
structure Prem (s : State) (r : Report) : Prop where
  contract : Rows.Contract s
  taken : Taken s r
  current : Current s r
  late : Case.late s r = false
  rows : SortedUniqueRows s
  evidence : SortedUniqueEvidence s
  named : reportedFailureNames s r ≠ []
  onMain : ∀ id ∈ reportedFailureNames s r, onMain (taskOf s.tasks id).1 = true

/-- The stepping the failure's report continues from: rule 17's taken step, or the step taken, its defects recorded. -/
def failSt (s : State) (t : Core.Time) (r : Report) : Stepping := (failureSt s t r).2

/-- The task's move on as after a pass, its run ending failed (`goesOnFailed`). -/
def failMove (s : State) (t : Core.Time) (r : Report) : Stepping :=
  moveOn (failSt s t r) (Case.index s r) (carried s t r) (ended s t r) { worked s t r with result := ResultFailed }

/-- The stepping before the settle: the move, then the technical reads. -/
def preSettle (s : State) (t : Core.Time) (r : Report) : Stepping :=
  readStep s t r (rateStep s t r (failMove s t r))

section
variable {s : State} {t : Core.Time} {r : Report}

theorem Prem.valid (h : Prem s r) : Workflow.Valid s r := ⟨h.taken, h.current⟩

theorem Prem.merged (h : Prem s r) : MergedFailed s t r := mergedFailed_of h.current h.named h.onMain

/-- Under the premises, `report` is the settle of `preSettle`, and the failure's stepping holds the closes, then the
defects, then the tell to the step's agent that its fail stands (`failTellsOf`, spec v135 "Work on main"). -/
theorem report_eq (h : Prem s r) :
    report s t r = ((settleAttestations (preSettle s t r)).s, (settleAttestations (preSettle s t r)).effects) ∧
    Same (failSt s t r).effects (closes s r ++ defectsOf s t r ++ failTellsOf s t r) := by
  obtain ⟨hS, pre, hpre, hp⟩ := merged_goes_on (t := t) h.valid h.late h.merged
  refine ⟨?_, hS⟩
  rw [hpre, hp]
  rfl

/-- The copy's `step` on a report event is its `report`. -/
theorem step_report {e : Event} (he : e.kind = EventReport) : step s e = report s e.«at» e.report := by
  unfold step
  simp only [he, beq_self_eq_true, ↓reduceIte]

end

end MergedFailureReads
end Workflow
