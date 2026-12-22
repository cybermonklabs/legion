import Cores.Workflow.GateRules
import Cores.Workflow.HandGroupFacts
import Cores.Workflow.Proofs

/-!
# The settle of the attestations, read from doc.go: `settle_moves`

In one pass of doc.go's "To settle the attestations", where the plan attests and the tree does not linger, each
task whose attestation is complete is made done (`AttestationComplete`). Then each task whose join is ready is
settled: one that implements nothing goes back to its first attesting place (`Rejoins`: `RejoinsIdle`,
`RejoinsWaiting`, and `RejoinsUnjoined`, which carries the join); another awaiting attestation moves on where its
work stands (`MovesOn`, `EndsStep`). `settle_moves` gives the frame and `AttestRule` for each task.

The copy's loop reads each task's join in the task list `finishAttested` left, and its row in the rows the moves
before it left. Both read what the input holds: the join readers read only ids, needs, lines, heads and whether steps
passed (`view`), which making a task done keeps, and a move writes rows of the task it moves only (`rowsOf_moveOn`).
-/

namespace Workflow

namespace SettleAttest

open SettleFrame

set_option linter.unusedSimpArgs false

/-! ## What the join readers read of a task -/

theorem view_eq {u v : Task} (h : view u = view v) :
    u.id = v.id ∧ u.needs = v.needs ∧ u.line = v.line ∧ u.passedHead = v.passedHead ∧
      u.joinedHead = v.joinedHead ∧ stepsPassed u = stepsPassed v := by
  simpa [view] using h

theorem ids_of_view {a b : List Task} (h : a.map view = b.map view) : a.map (·.id) = b.map (·.id) := by
  have := congrArg (List.map Prod.fst) h
  simpa [List.map_map, Function.comp_def, view] using this

theorem getD_view {a b : List Task} (h : a.map view = b.map view) (i : Nat) :
    view (a.getD i default) = view (b.getD i default) := by
  have h' := congrArg (fun l => l[i]?) h
  simp only [List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  rcases ha : a[i]? with _ | x <;> rcases hb : b[i]? with _ | y <;> simp_all

theorem taskIndex_ids {a b : List Task} (h : a.map (·.id) = b.map (·.id)) (id : String) :
    taskIndex a id = taskIndex b id := by
  rw [taskIndex_eq, taskIndex_eq, h]

theorem taskOf_view {a b : List Task} (h : a.map view = b.map view) (id : String) :
    (taskOf a id).2 = (taskOf b id).2 ∧ view (taskOf a id).1 = view (taskOf b id).1 := by
  unfold taskOf
  rw [taskIndex_ids (ids_of_view h) id]
  generalize taskIndex b id = p
  obtain ⟨i, ok⟩ := p
  cases ok
  · exact ⟨rfl, rfl⟩
  · exact ⟨rfl, getD_view h i⟩

theorem visitInputs_view {a b : List Task} (h : a.map view = b.map view) :
    ∀ (fuel : Nat) (id : String) (acc : List String × List String),
      visitInputs a fuel id acc = visitInputs b fuel id acc
  | 0, _, _ => rfl
  | fuel + 1, id, (seen, found) => by
    have ih := visitInputs_view h fuel
    obtain ⟨hok, hv⟩ := taskOf_view h id
    simp only [visitInputs]
    generalize taskOf a id = p at hok hv
    generalize taskOf b id = q at hok hv
    obtain ⟨u, ok⟩ := p
    obtain ⟨v, ok'⟩ := q
    dsimp only at hok hv ⊢
    subst hok
    obtain ⟨-, hn, hl, -⟩ := view_eq hv
    have himp : implements u = implements v := by unfold implements; rw [hl]
    have hfun : (fun acc need => visitInputs a fuel need acc) = (fun acc need => visitInputs b fuel need acc) := by
      funext acc need; exact ih need acc
    simp only [himp, hn, hfun]

theorem forIn_congr_ids {β : Type} {a b : List Task} (h : a.map (·.id) = b.map (·.id)) (init : β)
    (f : Task → β → Id (ForInStep β)) (hf : ∀ u v r, u.id = v.id → f u r = f v r) :
    forIn a init f = forIn b init f := by
  induction a generalizing b init with
  | nil =>
    cases b with
    | nil => rfl
    | cons _ _ => simp at h
  | cons x xs ih =>
    cases b with
    | nil => simp at h
    | cons y ys =>
      simp only [List.map_cons, List.cons.injEq] at h
      rw [List.forIn_cons, List.forIn_cons, hf x y init h.1]
      congr 1
      funext r
      cases r with
      | done _ => rfl
      | yield r => exact ih h.2 r

theorem implementationInputs_view {a b : List Task} (h : a.map view = b.map view) (t : Task) :
    implementationInputs a t = implementationInputs b t := by
  have hneeds : a.map (fun u => u.needs.length) = b.map (fun u => u.needs.length) := by
    have := congrArg (List.map (fun v : String × List String × List LineStep × String × String × Bool =>
      v.2.1.length)) h
    simpa [List.map_map, Function.comp_def, view] using this
  have hfuel : needsFuel a t = needsFuel b t := by unfold needsFuel; rw [hneeds]
  unfold implementationInputs
  simp only [hfuel, visitInputs_view h]
  congr 1
  congr 1
  funext s
  congr 1
  exact forIn_congr_ids (ids_of_view h) _ _ fun u v r huv => by simp only [huv]

theorem joinInputs_view {a b : List Task} (h : a.map view = b.map view) (t : Task) :
    joinInputs a t = joinInputs b t := by
  unfold joinInputs
  rw [implementationInputs_view h t]
  dsimp only
  congr 1
  congr 1
  congr 1
  funext id r
  obtain ⟨hok, hv⟩ := taskOf_view h id
  generalize taskOf a id = p at hok hv
  generalize taskOf b id = q at hok hv
  obtain ⟨u, ok⟩ := p
  obtain ⟨v, ok'⟩ := q
  dsimp only at hok hv ⊢
  subst hok
  obtain ⟨-, -, -, hp, hj, hs⟩ := view_eq hv
  rw [hp, hj, hs]

theorem joinedCurrent_view {a b : List Task} (h : a.map view = b.map view) (t : Task) :
    joinedCurrent a t = joinedCurrent b t := by
  unfold joinedCurrent
  rw [joinInputs_view h t]

/-! ## A task whose attestation is complete -/

theorem view_finished (s : State) (T : Task) : view (finished s T) = view T := by
  unfold finished
  split
  · rename_i h
    simp [view, stepsPassed, h.1]
  · rfl

theorem incomplete_iff (s : State) (t : Task) :
    (!inputsDone s.tasks t || !joinedCurrent s.tasks t || !taskAttested s t.id || !attesterCovered s t ||
      !containsAttestationHeads s t || !passedHeadCurrent s t) = true ↔ ¬ AttestationComplete s t := by
  unfold AttestationComplete
  simp only [Bool.or_eq_true, Bool.not_eq_true']
  constructor
  · rintro (((((h | h) | h) | h) | h) | h) ⟨h1, h2, h3, h4, h5, h6⟩ <;> simp_all
  · intro h
    refine Decidable.byContradiction fun hc => h ?_
    simp only [not_or, Bool.not_eq_false] at hc
    exact ⟨hc.1.1.1.1.1, hc.1.1.1.1.2, hc.1.1.1.2, hc.1.1.2, hc.1.2, hc.2⟩

theorem rows_tellInputHead (st : Stepping) (input source verdict head : String) :
    (tellInputHead st input source verdict head).s.rows = st.s.rows := by
  unfold tellInputHead
  simp only [Id.run_pure, Id.run_bind]
  refine forIn_invariant _ st _ (fun x => x.s.rows = st.s.rows) rfl ?_
  rintro id p h
  repeat' split
  all_goals first
    | exact h
    | simp only [ForInStep.run, emit]; exact h

theorem rows_queue (st : Stepping) (s : State) (T : Task) : (queueAttestationRead st s T).s.rows = st.s.rows := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals first | rfl | simp only [emit]

/-- `finishPass` makes done, in the round's state, each passed task whose attestation is complete, and keeps the
rows. -/
theorem finishPass_tasks (st : Stepping) :
    (finishPass st).s.tasks = st.s.tasks.map (finished st.s) ∧ (finishPass st).s.rows = st.s.rows := by
  let P := fun n (p : Stepping × Nat) => p.2 = n ∧ p.1.s.rows = st.s.rows ∧
      p.1.s.tasks.length = st.s.tasks.length ∧
      (∀ k, n ≤ k → p.1.s.tasks.getD k default = st.s.tasks.getD k default) ∧
      (∀ k, k < n → p.1.s.tasks.getD k default = finished st.s (st.s.tasks.getD k default))
  have key : ∀ x : Stepping × Nat, P st.s.tasks.length x →
      x.1.s.tasks = st.s.tasks.map (finished st.s) ∧ x.1.s.rows = st.s.rows := by
    rintro ⟨x, i⟩ ⟨-, hr, hl, -, hk⟩
    refine ⟨List.ext_getElem (by simp [hl]) fun k h1 h2 => ?_, hr⟩
    have := hk k (by omega)
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h1, Option.getD_some,
      List.getElem?_eq_getElem (show k < st.s.tasks.length by omega)] at this
    simpa using this
  unfold finishPass
  refine key _ (forIn_pos (P := P) _ _ _ ?_ ?_)
  · have hX : ∀ X : Stepping, X = (forIn st.s.tasks st fun t __s =>
        have st_1 := __s;
        if (!implements t || !stepsPassed t) = true then pure (ForInStep.yield st_1)
        else do
          let __s ←
            forIn st.s.evidence st_1 fun a __s =>
              have st := __s;
              if (a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass) = true then
                have st := tellInputHead st t.id t.passedHead "passed" a.readHead;
                pure (ForInStep.yield st)
              else pure (ForInStep.yield st)
          have st : Stepping := __s
          pure (ForInStep.yield st) : Id Stepping) → X.s.rows = st.s.rows ∧ X.s.tasks = st.s.tasks := by
      rintro X rfl
      refine forIn_invariant _ st _ (fun x => x.s.rows = st.s.rows ∧ x.s.tasks = st.s.tasks) ⟨rfl, rfl⟩ ?_
      intro _ x hx
      dsimp only
      split
      · exact hx
      · refine forIn_invariant _ x _ (fun x => x.s.rows = st.s.rows ∧ x.s.tasks = st.s.tasks) hx ?_
        intro _ y hy
        split
        · exact ⟨(rows_tellInputHead _ _ _ _ _).trans hy.1, (same_tellInputHead _ _ _ _ _).1.trans hy.2⟩
        · exact hy
    obtain ⟨hr, ht⟩ := hX _ rfl
    exact ⟨rfl, hr, by rw [ht], fun k _ => by rw [ht], fun k hk => absurd hk (Nat.not_lt_zero _)⟩
  · rintro n hn ⟨x, i⟩ ⟨hi, hr, hl, hpos, hpre⟩
    dsimp only at hi hr hl hpos hpre ⊢
    subst hi
    have hxn : x.s.tasks.getD i default = st.s.tasks.getD i default := hpos i (Nat.le_refl i)
    have hstep : ∀ y : Stepping, y.s.rows = st.s.rows → y.s.tasks.length = st.s.tasks.length →
        (∀ k, i + 1 ≤ k → y.s.tasks.getD k default = st.s.tasks.getD k default) →
        (∀ k, k < i → y.s.tasks.getD k default = finished st.s (st.s.tasks.getD k default)) →
        y.s.tasks.getD i default = finished st.s (st.s.tasks.getD i default) → P (i + 1) (y, i + 1) := by
      intro y h1 h2 h3 h4 h5
      refine ⟨rfl, h1, h2, h3, fun k hk => ?_⟩
      by_cases hki : k = i
      · rw [hki]; exact h5
      · exact h4 k (by omega)
    split
    · rename_i hnp
      refine ⟨_, rfl, hstep x hr hl (fun k hk => hpos k (by omega)) hpre ?_⟩
      have hnp' : (st.s.tasks.getD i default).state ≠ TaskPassed := by simpa using hnp
      rw [hxn]
      simp only [finished, hnp', false_and, ↓reduceIte]
    · rename_i hp
      have hp' : (st.s.tasks.getD i default).state = TaskPassed := by simpa using hp
      have hq := same_queue x st.s (st.s.tasks.getD i default)
      have hqr := rows_queue x st.s (st.s.tasks.getD i default)
      split
      · rename_i hc
        have hnc := (incomplete_iff st.s _).mp hc
        refine ⟨_, rfl, hstep _ (hqr.trans hr) (by rw [hq.1, hl]) (fun k hk => by rw [hq.1]; exact hpos k (by omega))
          (fun k hk => by rw [hq.1]; exact hpre k hk) ?_⟩
        rw [hq.1, hxn]
        simp only [finished, hnc, and_false, ↓reduceIte]
      · rename_i hc
        have hcomp : AttestationComplete st.s (st.s.tasks.getD i default) :=
          Decidable.byContradiction fun h => hc ((incomplete_iff st.s _).mpr h)
        have hil : i < (queueAttestationRead x st.s (st.s.tasks.getD i default)).s.tasks.length := by
          rw [hq.1, hl]; exact hn
        refine ⟨_, rfl, hstep _ (hqr.trans hr) (by simp only [putTask, List.length_set]; rw [hq.1, hl])
          (fun k hk => by simp only [putTask]; rw [getD_set_ne (by omega), hq.1]; exact hpos k (by omega))
          (fun k hk => by simp only [putTask]; rw [getD_set_ne (by omega), hq.1]; exact hpre k hk) ?_⟩
        simp only [putTask]
        rw [getD_set_self hil, hq.1, hxn]
        simp only [finished, hp', hcomp, and_self, ↓reduceIte]

/-! ## One round of the copy is `roundWritten` -/

theorem tells_inner (t : Task) : ∀ (evs : List Attestation) (st : Stepping),
    (forIn (m := Id) evs st fun a r =>
      if (a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass) = true then
        pure (ForInStep.yield (tellInputHead r t.id t.passedHead "passed" a.readHead))
      else pure (ForInStep.yield r)) =
    evs.foldl (fun st a =>
      if (a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass) = true then
        tellInputHead st t.id t.passedHead "passed" a.readHead
      else st) st
  | [], _ => rfl
  | a :: evs, st => by
    simp only [List.forIn_cons, List.foldl_cons]
    split <;> exact tells_inner t evs _

theorem tells_outer (evs : List Attestation) : ∀ (L : List Task) (st : Stepping),
    (forIn (m := Id) L st fun t r =>
      if (!implements t || !stepsPassed t) = true then pure (ForInStep.yield r)
      else do
        let r ← forIn evs r fun a r =>
          if (a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass) = true then
            pure (ForInStep.yield (tellInputHead r t.id t.passedHead "passed" a.readHead))
          else pure (ForInStep.yield r)
        pure (ForInStep.yield r)) =
    L.foldl (fun st t =>
      if (!implements t || !stepsPassed t) = true then st
      else evs.foldl (fun st a =>
        if (a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass) = true then
          tellInputHead st t.id t.passedHead "passed" a.readHead
        else st) st) st
  | [], _ => rfl
  | t :: L, st => by
    simp only [List.forIn_cons, List.foldl_cons]
    split
    · exact tells_outer evs L _
    · rw [← tells_inner t evs st]
      exact tells_outer evs L _

theorem queue_with_tasks (R : Stepping) (s : State) (t : Task) (ts : List Task) :
    queueAttestationRead { R with s.tasks := ts } s t = { queueAttestationRead R s t with s.tasks := ts } := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals first | rfl | simp [emit]

theorem reads_with_tasks (s : State) : ∀ (L : List Task) (R : Stepping) (ts : List Task),
    L.foldl (fun st t => if (t.state != TaskPassed) = true then st else queueAttestationRead st s t)
      { R with s.tasks := ts } =
    { L.foldl (fun st t => if (t.state != TaskPassed) = true then st else queueAttestationRead st s t) R with
      s.tasks := ts }
  | [], _, _ => rfl
  | t :: L, R, ts => by
    simp only [List.foldl_cons]
    split
    · exact reads_with_tasks s L R ts
    · rw [queue_with_tasks]
      exact reads_with_tasks s L _ ts

theorem reads_loop (s : State) : ∀ (L : List Task) (st : Stepping) (i : Nat),
    ∃ ts, (forIn (m := Id) L (st, i) fun t r =>
      if (t.state != TaskPassed) = true then pure (ForInStep.yield (r.fst, r.snd + 1))
      else
        if (!inputsDone s.tasks t || !joinedCurrent s.tasks t || !taskAttested s t.id || !attesterCovered s t ||
            !containsAttestationHeads s t || !passedHeadCurrent s t) = true then
          pure (ForInStep.yield (queueAttestationRead r.fst s t, r.snd + 1))
        else
          pure (ForInStep.yield ({ queueAttestationRead r.fst s t with
            s.tasks := putTask (queueAttestationRead r.fst s t).s.tasks r.snd
              { (queueAttestationRead r.fst s t).s.tasks.getD r.snd default with state := TaskDone, wait := "" } },
            r.snd + 1))).fst =
      { L.foldl (fun st t => if (t.state != TaskPassed) = true then st else queueAttestationRead st s t) st with
        s.tasks := ts }
  | [], st, _ => ⟨st.s.tasks, rfl⟩
  | t :: L, st, i => by
    simp only [List.forIn_cons, List.foldl_cons]
    split
    · exact reads_loop s L st (i + 1)
    · split
      · exact reads_loop s L _ (i + 1)
      · obtain ⟨ts, h⟩ := reads_loop s L { queueAttestationRead st s t with
          s.tasks := putTask (queueAttestationRead st s t).s.tasks i
            { (queueAttestationRead st s t).s.tasks.getD i default with state := TaskDone, wait := "" } } (i + 1)
        refine ⟨ts, h.trans ?_⟩
        rw [reads_with_tasks]

/-- doc.go:662-663, one pass of the copy's finish is one round whole: its tells, its reads, and each task whose
attestation is complete made done (`roundWritten`). -/
theorem finishPass_eq (X : Stepping) : finishPass X = roundWritten X := by
  obtain ⟨ts, h⟩ := reads_loop X.s X.s.tasks (roundTells X) 0
  have e1 : finishPass X = { roundReads X.s (roundTells X) with s.tasks := ts } := by
    unfold finishPass
    simp only [Id.run_bind]
    rw [tells_outer]
    exact h
  have e2 : (finishPass X).s.tasks = ts := by rw [e1]
  rw [e1]
  unfold roundWritten
  rw [← e2, (finishPass_tasks X).1]
  rfl

theorem finishRounds_inv (I : Stepping → Prop) (hI : ∀ x, I x → I (finishPass x)) :
    ∀ (fuel : Nat) (x : Stepping), I x → I (finishRounds fuel x)
  | 0, _, h => h
  | fuel + 1, x, h => by
    unfold finishRounds
    dsimp only
    split
    · exact hI x h
    · exact finishRounds_inv I hI fuel _ (hI x h)

theorem getD_map_task (l : List Task) (f : Task → Task) {j : Nat} (hj : j < l.length) :
    (l.map f).getD j default = f (l.getD j default) := by
  simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, hj]

theorem map_view_finished (s : State) (l : List Task) : (l.map (finished s)).map view = l.map view := by
  rw [List.map_map]
  exact List.map_congr_left fun T _ => view_finished s T

theorem finishAttested_rows_view (st : Stepping) :
    (finishAttested st).s.rows = st.s.rows ∧ (finishAttested st).s.tasks.map view = st.s.tasks.map view := by
  refine finishRounds_inv (fun x => x.s.rows = st.s.rows ∧ x.s.tasks.map view = st.s.tasks.map view) ?_ _ _
    ⟨rfl, rfl⟩
  rintro x ⟨hr, hv⟩
  obtain ⟨ht, hr'⟩ := finishPass_tasks x
  exact ⟨hr'.trans hr, by rw [ht, map_view_finished, hv]⟩

/-- A passed task whose attestation is complete is made done. -/
theorem finishAttested_done (st : Stepping) {j : Nat} (hj : j < st.s.tasks.length)
    (hp : (st.s.tasks.getD j default).state = TaskPassed)
    (hc : AttestationComplete st.s (st.s.tasks.getD j default)) :
    (finishAttested st).s.tasks.getD j default =
      { st.s.tasks.getD j default with state := TaskDone, wait := "" } := by
  have h1 : (finishPass st).s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } := by
    rw [(finishPass_tasks st).1, getD_map_task _ _ hj]
    simp only [finished, hp, hc, and_self, ↓reduceIte]
  have hd : ∀ x : Stepping, x.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } →
      (finishPass x).s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } := by
    intro x hx
    rcases (whole_finishPass x).2 j with h | ⟨h, -⟩
    · rw [h, hx]
    · rw [hx] at h; exact absurd h done_ne_passed
  rw [finishAttested, finishRounds]
  dsimp only
  split
  · exact h1
  · exact finishRounds_inv _ hd _ _ h1

/-- A passed task whose join is not current is never made done. -/
theorem finishAttested_keeps (st : Stepping) {j : Nat} (hj : j < st.s.tasks.length)
    (hcur : joinedCurrent st.s.tasks (st.s.tasks.getD j default) = false) :
    (finishAttested st).s.tasks.getD j default = st.s.tasks.getD j default := by
  refine (finishRounds_inv (fun x => x.s.tasks.map view = st.s.tasks.map view ∧
    x.s.tasks.getD j default = st.s.tasks.getD j default) ?_ _ _ ⟨rfl, rfl⟩).2
  rintro x ⟨hv, hx⟩
  obtain ⟨ht, -⟩ := finishPass_tasks x
  have hjx : j < x.s.tasks.length := by rw [length_of_ids (ids_of_view hv)]; exact hj
  refine ⟨by rw [ht, map_view_finished, hv], ?_⟩
  rw [ht, getD_map_task _ _ hjx, hx]
  have hnc : ¬ AttestationComplete x.s (st.s.tasks.getD j default) := fun h => by
    have := h.2.1
    rw [joinedCurrent_view hv, hcur] at this
    exact absurd this (by decide)
  simp only [finished, hnc, and_false, ↓reduceIte]

/-! ## The rows of another task

`rowOf_filter`, `rowOf_putRow_ne`, `enteredRow_task` and `rowOf_map_fix` are in `Proofs.lean`: the report clauses there
read them. -/

theorem RowsOf.refl (id : String) (a : Stepping) : RowsOf id a a := fun _ _ => rfl

theorem RowsOf.trans {id : String} {a b c : Stepping} (h1 : RowsOf id a b) (h2 : RowsOf id b c) : RowsOf id a c :=
  fun p r => (h2 p r).trans (h1 p r)

theorem RowsOf.of_eq {id : String} {a b : Stepping} (h : b.s.rows = a.s.rows) : RowsOf id a b :=
  fun p r => by rw [h]

theorem RowsOf.put {id : String} {a b : Stepping} {row : Row} (h : b.s.rows = putRow a.s.rows row)
    (hne : row.task ≠ id) : RowsOf id a b :=
  fun p r => by rw [h, rowOf_putRow_ne hne]

theorem mergeAttested_rows (st : Stepping) (ti : Nat) : (mergeAttested st ti).2.s.rows = st.s.rows := by
  rw [mergeAttested_reads]
  dsimp only
  split
  · exact (finishAttested_rows_view st).1
  · exact (rows_queue _ _ _).trans (finishAttested_rows_view st).1

theorem waitAttestation_rows (st : Stepping) (j : Nat) : (waitAttestation st j).s.rows = st.s.rows := by
  obtain ⟨-, -, -, ⟨tasks, ra, L, O, hs⟩, -, -⟩ := waitAttestation_withdraws st j
  rw [hs]

theorem passAttested_rows (st : Stepping) (j : Nat) : (passAttested st j).2.s.rows = st.s.rows := by
  rw [passAttested_eq, recordThen_eq, passGate_eq]
  have hR := mergeAttested_rows { st with s.tasks := putTask st.s.tasks j (passRecorded st j).1 } j
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j (passRecorded st j).1 } j = R at hR ⊢
  split
  · split
    · exact (waitAttestation_rows _ _).trans hR
    · split
      · exact hR
      · exact hR
  · split <;> rfl

theorem passRecorded_line (st : Stepping) (ti : Nat) :
    (passRecorded st ti).1.line = (st.s.tasks.getD ti default).line := by
  unfold passRecorded
  dsimp only
  split
  · split <;> rfl
  · rfl

theorem passRecorded_at (st : Stepping) (ti : Nat) :
    (passRecorded st ti).1.«at» = (st.s.tasks.getD ti default).«at» := by
  unfold passRecorded
  dsimp only
  split
  · split <;> rfl
  · rfl

/-- A move held at the merge's gate is a move where the gate is read. -/
theorem passAttested_held_gate (st : Stepping) (j : Nat) (h : (passAttested st j).1 = true) :
    GateRead (st.s.tasks.getD j default) := by
  rw [passAttested_eq, recordThen_eq, passGate_eq] at h
  split at h
  · rename_i hc
    simp only [Bool.and_eq_true, decide_eq_true_eq] at hc
    obtain ⟨⟨⟨-, hm⟩, hl⟩, hlt⟩ := hc
    unfold merges at hm
    rw [passRecorded_line] at hm
    rw [passRecorded_at, passRecorded_line] at hlt
    unfold lastStepOf at hl
    simp only [Bool.and_eq_true, Bool.not_eq_true'] at hl
    exact ⟨hm, hl.1, hl.2, hlt⟩
  · split at h <;> exact absurd h Bool.false_ne_true

/-! ## The group's entry (`Entry`'s eighth case)

Where no hold applies and the entered task stands at a step place of a group of joined steps, the entry is the group's
(`enterGroup`, Go's `enter` branch). The entry leaves the old occupants, clears the accepted-place row, retires the
old runs at the destination, clears the group's take, withdraws the group's held starts (`mootAgentTask`), and enters
its members in order (`enterMembers`). The frame below keeps the rows, owed starts and held starts of every other task. -/

/-- The task the group's entry puts at the entered index: `T'` as `Entry` waits it, its group's take cleared. -/
abbrev groupWaiting (T' : Task) : Task :=
  { (if HoldPoint T' then { T' with retroHeldTold := [] } else T') with groupTaken := [], groupReturnTo := 0 }

private abbrev groupRetireInput (B : Stepping) (i : Nat) (T' waiting : Task) : Stepping :=
  { B with
    s.tasks := B.s.tasks.set i waiting,
    s.runningAgents := leftAgents B.s T'.id,
    s.rows := (clearSignOff B T').s.rows }

private abbrev groupRetired (B : Stepping) (i : Nat) (T' : Task) : Stepping :=
  let waiting := if HoldPoint T' then { T' with retroHeldTold := [] } else T'
  endGroupEntryRuns (groupRetireInput B i T' waiting) waiting ((groupOf waiting).getLastD waiting.«at»)

private abbrev groupPrepared (B : Stepping) (i : Nat) (T' : Task) : Stepping :=
  { groupRetired B i T' with s.tasks := B.s.tasks.set i (groupWaiting T') }

/-- The stepping the group's entry leaves (`Entry`'s eighth case, with default freshness). -/
abbrev groupEntry (B : Stepping) (i : Nat) (T' : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) :
    Stepping :=
  enterMembers (mootAgentTask (groupPrepared B i T') T'.id Core.EntrySuperseded)
    (groupWaiting T') mb c reason (groupOf (groupWaiting T')) ended

theorem groupWaiting_id (T' : Task) : (groupWaiting T').id = T'.id := by
  show (if HoldPoint T' then { T' with retroHeldTold := [] } else T').id = T'.id
  split <;> rfl

theorem groupWaiting_line (T' : Task) : (groupWaiting T').line = T'.line := by
  show (if HoldPoint T' then { T' with retroHeldTold := [] } else T').line = T'.line
  split <;> rfl

theorem groupWaiting_at (T' : Task) : (groupWaiting T').«at» = T'.«at» := by
  show (if HoldPoint T' then { T' with retroHeldTold := [] } else T').«at» = T'.«at»
  split <;> rfl

theorem groupWaiting_state (T' : Task) : (groupWaiting T').state = T'.state := by
  show (if HoldPoint T' then { T' with retroHeldTold := [] } else T').state = T'.state
  split <;> rfl

theorem groupWaiting_wait (T' : Task) : (groupWaiting T').wait = T'.wait := by
  show (if HoldPoint T' then { T' with retroHeldTold := [] } else T').wait = T'.wait
  split <;> rfl

theorem groupWaiting_needs (T' : Task) : (groupWaiting T').needs = T'.needs := by
  show (if HoldPoint T' then { T' with retroHeldTold := [] } else T').needs = T'.needs
  split <;> rfl

theorem groupWaiting_pass (T' : Task) : (groupWaiting T').pass = T'.pass := by
  show (if HoldPoint T' then { T' with retroHeldTold := [] } else T').pass = T'.pass
  split <;> rfl

theorem groupWaiting_stepPlace {T' : Task} (hg : (grouped T' && isStepPlace T' T'.«at») = true) :
    isStepPlace (groupWaiting T') (groupWaiting T').«at» = true := by
  rw [isStepPlace_congr (groupWaiting_line T'), groupWaiting_at]
  exact ((Bool.and_eq_true _ _).mp hg).2

theorem groupWaiting_grouped {T' : Task} (hg : (grouped T' && isStepPlace T' T'.«at») = true) :
    grouped (groupWaiting T') = true := by
  rw [grouped_congr (groupWaiting_line T') (groupWaiting_at T')]
  exact ((Bool.and_eq_true _ _).mp hg).1

/-- `Entry`'s eighth case, read off: where no hold applies and the task stands at a step place of a group, the output
is the group's entry. -/
theorem entry_group {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) (hh : (retroHoldOf B.s T').2 = false)
    (hc : childrenHold B T' ended.phase = false) (hg : (grouped T' && isStepPlace T' T'.«at») = true) :
    EntryOutput (groupEntry B i T' mb c reason ended).s (groupEntry B i T' mb c reason ended).s.lastEffect
      (groupEntry B i T' mb c reason ended).s.runningAgents (groupEntry B i T' mb c reason ended).effects suffix s'
      effs := by
  unfold Entry at h
  dsimp only at h
  have hm : groupOf (groupWaiting T') =
      groupOf (if HoldPoint T' then { T' with retroHeldTold := [] } else T') := groupOf_congr rfl rfl
  unfold groupEntry
  rw [hm]
  simpa only [groupPrepared, groupRetired, groupRetireInput, groupWaiting, clearSignOff_rows]
    using h.2.2.2.2.2.2.2 hh hc hg

/-! ### What a member's entry keeps -/

theorem mem_take_drop_of_ne {l : List AgentWaiter} {w : AgentWaiter} {i : Nat} (hw : w ∈ l)
    (hne : w ≠ l.getD i default) : w ∈ l.take i ++ l.drop (i + 1) := by
  by_cases hi : i < l.length
  · rw [← List.take_append_drop i l, List.drop_eq_getElem_cons hi] at hw
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some] at hne
    rcases List.mem_append.1 hw with h | h
    · exact List.mem_append_left _ h
    · rcases List.mem_cons.1 h with h | h
      · exact absurd h hne
      · exact List.mem_append_right _ h
  · rw [List.take_of_length_le (by omega), List.drop_of_length_le (by omega), List.append_nil]
    exact hw

/-- A withdrawal of waits (`mootAgentWaits`) keeps every wait it does not name. -/
theorem mootAgentWaits_keeps (st : Stepping) (of : AgentWaiter → Bool) (by_ : Core.Withdrawal) (w : AgentWaiter)
    (hw : w ∈ st.s.agentWaiters) (hof : of w = false) : w ∈ (mootAgentWaits st of by_).s.agentWaiters := by
  unfold mootAgentWaits
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_invariant (β := Stepping × Nat) _ _ _ (fun p => w ∈ p.1.s.agentWaiters) hw ?_
  intro _ b hb
  split
  · exact hb
  · rename_i hc
    have hof' : of (b.1.s.agentWaiters.getD b.2 default) = true := by simpa using hc
    have hne : w ≠ b.1.s.agentWaiters.getD b.2 default := fun he => by
      rw [← he, hof] at hof'
      exact Bool.false_ne_true hof'
    split
    · exact mem_take_drop_of_ne hb hne
    · exact mem_take_drop_of_ne hb hne

/-- A member's entry of task `id` at place `q` keeps, from `a` to `b`: the effects, which it only appends to; every
other task's rows; every owed start but `id`'s at `q`, adding none of another task; and every held start but `id`'s
at `q`. Each part of a member's entry keeps it, but the put of the member's own held start in the agent queue
(`waitMember`), which `MemberWrites` reads. -/
structure MemberKeeps (id : String) (q : Int64) (a b : Stepping) : Prop where
  effects : ∃ m, b.effects = a.effects ++ m
  rows : ∀ x, x ≠ id → ∀ p r, rowOf b.s.rows x p r = rowOf a.s.rows x p r
  owedOut : ∀ o ∈ a.s.owed, (o.task ≠ id ∨ o.place ≠ q) → o ∈ b.s.owed
  owedIn : ∀ o ∈ b.s.owed, o.task ≠ id → o ∈ a.s.owed
  waiters : ∀ w ∈ a.s.agentWaiters, (w.task ≠ id ∨ w.place ≠ q) → w ∈ b.s.agentWaiters

theorem MemberKeeps.refl (id : String) (q : Int64) (a : Stepping) : MemberKeeps id q a a :=
  ⟨⟨[], (List.append_nil _).symm⟩, fun _ _ _ _ => rfl, fun _ h _ => h, fun _ h _ => h, fun _ h _ => h⟩

theorem MemberKeeps.of_eq {id : String} {q : Int64} {a b c : Stepping} (h : MemberKeeps id q a b)
    (he : ∃ m, c.effects = b.effects ++ m) (hr : c.s.rows = b.s.rows) (ho : c.s.owed = b.s.owed)
    (hw : c.s.agentWaiters = b.s.agentWaiters) : MemberKeeps id q a c := by
  obtain ⟨m0, h0⟩ := h.effects
  obtain ⟨m1, h1⟩ := he
  exact ⟨⟨m0 ++ m1, by rw [h1, h0, List.append_assoc]⟩, fun x hx p r => by rw [hr]; exact h.rows x hx p r,
    fun o ho' hn => by rw [ho]; exact h.owedOut o ho' hn, fun o ho' hn => h.owedIn o (by rw [← ho]; exact ho') hn,
    fun w hw' hn => by rw [hw]; exact h.waiters w hw' hn⟩

theorem MemberKeeps.emit {id : String} {q : Int64} {a b : Stepping} (e : Effect) (h : MemberKeeps id q a b) :
    MemberKeeps id q a (Workflow.emit b e).2 :=
  h.of_eq ⟨[_], rfl⟩ rfl rfl rfl

theorem MemberKeeps.tellEnded {id : String} {q : Int64} {a b : Stepping} (n : Notice) (h : MemberKeeps id q a b) :
    MemberKeeps id q a (Workflow.tellEnded b n) := by
  unfold Workflow.tellEnded
  split
  · exact h.emit _
  · exact h

theorem MemberKeeps.owe {id : String} {q : Int64} {a b : Stepping} (kind : EffectKind) (o : Owe) (ho : o.task = id)
    (h : MemberKeeps id q a b) : MemberKeeps id q a (Workflow.owe b kind o) := by
  obtain ⟨m0, h0⟩ := h.effects
  rw [owe_eq]
  refine ⟨⟨m0 ++ owedEffects b.s kind (b.s.lastEffect + 1) o, ?_⟩, h.rows,
    fun o' ho' hn => List.mem_append_left _ (h.owedOut o' ho' hn), fun o' ho' hn => ?_, h.waiters⟩
  · show b.effects ++ owedEffects b.s kind (b.s.lastEffect + 1) o = _
    rw [h0, List.append_assoc]
  · rcases List.mem_append.1 ho' with ho' | ho'
    · exact h.owedIn o' ho' hn
    · rw [List.mem_singleton] at ho'
      subst ho'
      exact absurd ho hn

theorem MemberKeeps.mootOwed {id : String} {q : Int64} {a b : Stepping} (m : Owed → Bool) (by_ : Core.Withdrawal)
    (hm : ∀ o, m o = true → o.task = id ∧ o.place = q) (h : MemberKeeps id q a b) :
    MemberKeeps id q a (Workflow.mootOwed b m by_) := by
  obtain ⟨m0, h0⟩ := h.effects
  rw [mootOwed_eq]
  refine ⟨⟨m0 ++ emitted (mootOf b.s.issue by_) b.s.lastEffect (b.s.owed.filter m), ?_⟩, h.rows,
    fun o ho hn => List.mem_filter.2 ⟨h.owedOut o ho hn, ?_⟩,
    fun o ho hn => h.owedIn o (List.mem_filter.1 ho).1 hn, h.waiters⟩
  · show b.effects ++ emitted (mootOf b.s.issue by_) b.s.lastEffect (b.s.owed.filter m) = _
    rw [h0, List.append_assoc]
  · show (!m o) = true
    cases hmo : m o
    · rfl
    · obtain ⟨h1, h2⟩ := hm o hmo
      rcases hn with hn | hn
      · exact absurd h1 hn
      · exact absurd h2 hn

theorem MemberKeeps.rememberRunningAgent {id : String} {q : Int64} {a b : Stepping} (u : Task) (step : LineStep)
    (claim : String) (h : MemberKeeps id q a b) :
    MemberKeeps id q a (Workflow.rememberRunningAgent b u step claim) := by
  obtain ⟨ra, hr⟩ := rememberRunningAgent_eq b u step claim
  rw [hr]
  exact h.of_eq ⟨[], (List.append_nil _).symm⟩ rfl rfl rfl

theorem MemberKeeps.mootAgentMember {id : String} {q : Int64} {a b : Stepping} (by_ : Core.Withdrawal)
    (h : MemberKeeps id q a b) : MemberKeeps id q a (Workflow.mootAgentMember b id q by_) := by
  obtain ⟨ws, L, m, he⟩ := mootAgentMember_eq b id q by_
  have hk : ∀ w ∈ b.s.agentWaiters, (w.task ≠ id ∨ w.place ≠ q) →
      w ∈ (Workflow.mootAgentMember b id q by_).s.agentWaiters := fun w hw hn =>
    mootAgentWaits_keeps b _ by_ w hw (by rcases hn with hn | hn <;> simp [hn])
  rw [he] at hk ⊢
  obtain ⟨m0, h0⟩ := h.effects
  exact ⟨⟨m0 ++ m, by show b.effects ++ m = _; rw [h0, List.append_assoc]⟩, h.rows, h.owedOut, h.owedIn,
    fun w hw hn => hk w (h.waiters w hw hn) hn⟩

theorem MemberKeeps.updOn {id : String} {q : Int64} {a b : Stepping} {s' : State} {g : Option GroupTake}
    {cy : List GroupReport} (at' : Core.Time) (hr : s'.rows = b.s.rows) (ho : s'.owed = b.s.owed)
    (hw : s'.agentWaiters = b.s.agentWaiters) (h : MemberKeeps id q a b) :
    MemberKeeps id q a { s := s', effects := b.effects, «at» := at', group := g, carry := cy } :=
  h.of_eq ⟨[], (List.append_nil _).symm⟩ hr ho hw

theorem MemberKeeps.rowPut {id : String} {q : Int64} {a b : Stepping} {s' : State} {g : Option GroupTake}
    {cy : List GroupReport} {row : Row} (at' : Core.Time) (hr : s'.rows = putRow b.s.rows row)
    (ho : s'.owed = b.s.owed) (hw : s'.agentWaiters = b.s.agentWaiters) (ht : row.task = id)
    (h : MemberKeeps id q a b) :
    MemberKeeps id q a { s := s', effects := b.effects, «at» := at', group := g, carry := cy } :=
  ⟨h.effects,
    fun x hx p r => by
      show rowOf s'.rows x p r = _
      rw [hr, rowOf_putRow_ne (by rw [ht]; exact Ne.symm hx)]
      exact h.rows x hx p r,
    fun o ho' hn => by show o ∈ s'.owed; rw [ho]; exact h.owedOut o ho' hn,
    fun o ho' hn => h.owedIn o (by rw [← ho]; exact ho') hn,
    fun w hw' hn => by show w ∈ s'.agentWaiters; rw [hw]; exact h.waiters w hw' hn⟩

/-- The row an entry writes at its place (`rowsIf`), of the task `id`. -/
theorem MemberKeeps.rowsIf {id : String} {q : Int64} {a b : Stepping} (t : Task) (step : LineStep) (ht : t.id = id)
    (h : MemberKeeps id q a b) : MemberKeeps id q a (Rows.EnterExact.rowsIf b t step) := by
  unfold Rows.EnterExact.rowsIf
  split
  · exact ⟨h.effects,
      fun x hx p r => by
        show rowOf (putRow b.s.rows (enteredRow b.s t step).1) x p r = _
        rw [rowOf_putRow_ne (by rw [enteredRow_task, ht]; exact Ne.symm hx)]
        exact h.rows x hx p r,
      h.owedOut, h.owedIn, h.waiters⟩
  · exact h

private theorem rowOf_clearSignOff_other (b : Stepping) (t : Task) (x : String) (hx : x ≠ t.id)
    (p : Int64) (r : String) : rowOf (clearSignOff b t).s.rows x p r = rowOf b.s.rows x p r := by
  rw [clearSignOff_rows]
  split
  · refine rowOf_map_fix _ (fun row => ?_) (fun row hr => ?_) p r _
    · split <;> exact ⟨rfl, rfl, rfl⟩
    · have hn : (row.task == t.id) = false := by rw [hr]; simpa using hx
      simp only [hn, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
  · rfl

private theorem MemberKeeps.clearSignOff {id : String} {q : Int64} {a b : Stepping} (t : Task)
    (ht : t.id = id) (h : MemberKeeps id q a b) : MemberKeeps id q a (Workflow.clearSignOff b t) := by
  have hr (x : String) (hx : x ≠ id) (p : Int64) (r : String) :
      rowOf (Workflow.clearSignOff b t).s.rows x p r = rowOf a.s.rows x p r :=
    (rowOf_clearSignOff_other b t x (by rw [ht]; exact hx) p r).trans (h.rows x hx p r)
  obtain ⟨rows, he⟩ := clearSignOff_eq b t
  rw [he] at hr ⊢
  exact ⟨h.effects, hr, h.owedOut, h.owedIn, h.waiters⟩

open Lean Elab Tactic in
/-- Fails unless the goal is `MemberKeeps` of a `Stepping.mk` literal, so `MemberKeeps.updOn` is tried on a record
update alone (as `guard_literal_state` guards `WriteShape.updOn`). -/
elab "guard_member_literal" : tactic => do
  let goal := (← instantiateMVars (← getMainTarget)).consumeMData
  unless goal.isAppOfArity ``Workflow.SettleAttest.MemberKeeps 4 &&
      (goal.getArg! 3).isAppOfArity ``Workflow.Stepping.mk 5 do
    throwError "guard_member_literal: the state is not a `Stepping.mk` literal"

/-- Closes `MemberKeeps id q a p` where `p` is `base`'s stepping after the parts of a member's entry: emits,
notices, owes of `id`, withdrawals of `id`'s owed starts at `q` and of its held starts at `q`, the record of its
running agent, clearing its acceptance, and record updates that keep the rows, or put a row of `id`, and keep the owed
and held starts. -/
macro "member_keeps" base:term : tactic => `(tactic| repeat (first
  | with_reducible exact $base
  | with_reducible apply MemberKeeps.emit
  | with_reducible apply MemberKeeps.tellEnded
  | (with_reducible apply MemberKeeps.owe; rfl)
  | (with_reducible refine MemberKeeps.mootOwed _ _ (fun o ho => by
      simp only [Bool.and_eq_true, beq_iff_eq] at ho
      first | exact ho | exact ⟨ho.1.1, ho.1.2⟩) ?_)
  | with_reducible apply MemberKeeps.rememberRunningAgent
  | with_reducible apply MemberKeeps.mootAgentMember
  | (refine MemberKeeps.clearSignOff _ rfl ?_)
  | (guard_member_literal; with_reducible refine MemberKeeps.updOn _ rfl rfl rfl ?_)
  | (refine MemberKeeps.rowPut _ rfl rfl rfl (enteredRow_task _ _ _) ?_)
  | (refine MemberKeeps.rowsIf _ _ rfl ?_)))

/-- A member's entry of task `id` at place `q`, from `a` to `b`: as `MemberKeeps`, but a held start of `id` at
another place may give way to the member's own, held at `q`, where the agent queue's order (`put`: by since, task
and episode) equates the two; the member's own then has the episode of the start it replaced, the id of one of the
effects the entry appends. -/
structure MemberWrites (id : String) (q : Int64) (a b : Stepping) : Prop where
  effects : ∃ m, b.effects = a.effects ++ m
  rows : ∀ x, x ≠ id → ∀ p r, rowOf b.s.rows x p r = rowOf a.s.rows x p r
  owedOut : ∀ o ∈ a.s.owed, (o.task ≠ id ∨ o.place ≠ q) → o ∈ b.s.owed
  owedIn : ∀ o ∈ b.s.owed, o.task ≠ id → o ∈ a.s.owed
  others : ∀ w ∈ a.s.agentWaiters, w.task ≠ id → w ∈ b.s.agentWaiters
  own : ∀ w ∈ a.s.agentWaiters, w.task = id → w.place ≠ q → w ∈ b.s.agentWaiters ∨
    ∃ w' ∈ b.s.agentWaiters, w'.task = id ∧ w'.place = q ∧ w'.episode = w.episode ∧
      ∃ m, b.effects = a.effects ++ m ∧ ∃ f ∈ m, f.id = w'.episode

theorem MemberKeeps.writes {id : String} {q : Int64} {a b : Stepping} (h : MemberKeeps id q a b) :
    MemberWrites id q a b :=
  ⟨h.effects, h.rows, h.owedOut, h.owedIn, fun w hw hn => h.waiters w hw (Or.inl hn),
    fun w hw _ hp => Or.inl (h.waiters w hw (Or.inr hp))⟩

theorem MemberWrites.grow {id : String} {q : Int64} {a b c : Stepping} (h : MemberWrites id q a b)
    (he : ∃ m, c.effects = b.effects ++ m) (hr : c.s.rows = b.s.rows) (ho : c.s.owed = b.s.owed)
    (hw : c.s.agentWaiters = b.s.agentWaiters) : MemberWrites id q a c := by
  obtain ⟨m1, h1⟩ := he
  obtain ⟨m0, h0⟩ := h.effects
  refine ⟨⟨m0 ++ m1, by rw [h1, h0, List.append_assoc]⟩, fun x hx p r => by rw [hr]; exact h.rows x hx p r,
    fun o ho' hn => by rw [ho]; exact h.owedOut o ho' hn, fun o ho' hn => h.owedIn o (by rw [← ho]; exact ho') hn,
    fun w hw' hn => by rw [hw]; exact h.others w hw' hn, fun w hw' ht hp => ?_⟩
  rcases h.own w hw' ht hp with hk | ⟨w', hw'', e1, e2, e3, m, hm, f, hf, hfi⟩
  · exact Or.inl (by rw [hw]; exact hk)
  · exact Or.inr ⟨w', by rw [hw]; exact hw'', e1, e2, e3, m ++ m1, by rw [h1, hm, List.append_assoc], f,
      List.mem_append_left _ hf, hfi⟩

theorem MemberWrites.tellEnded {id : String} {q : Int64} {a b : Stepping} (n : Notice) (h : MemberWrites id q a b) :
    MemberWrites id q a (Workflow.tellEnded b n) := by
  unfold Workflow.tellEnded
  split
  · exact h.grow ⟨[_], rfl⟩ rfl rfl rfl
  · exact h

/-- A member's wait (`waitMember`): its withdrawal of the member's own waits, then its `await_agent` and its open,
and its held start put in the agent queue, ordered by since, task and episode; the held start's episode is the
`await_agent`'s id. -/
theorem waitMember_lists (b : Stepping) (t : Task) (q : Int64) (step : LineStep) (start : Owe) (since : Core.Time) :
    ∃ (w : AgentWaiter) (cmp : AgentWaiter → AgentWaiter → Ordering) (x y : Effect),
      (Workflow.waitMember b t q step start since).s.rows =
        (Workflow.mootAgentMember b t.id q Core.EntrySuperseded).s.rows ∧
      (Workflow.waitMember b t q step start since).s.owed =
        (Workflow.mootAgentMember b t.id q Core.EntrySuperseded).s.owed ∧
      (Workflow.waitMember b t q step start since).s.agentWaiters =
        put (Workflow.mootAgentMember b t.id q Core.EntrySuperseded).s.agentWaiters w cmp ∧
      (Workflow.waitMember b t q step start since).effects =
        (Workflow.mootAgentMember b t.id q Core.EntrySuperseded).effects ++ [x] ++ [y] ∧
      w.task = t.id ∧ w.place = q ∧ x.id = w.episode ∧ x.kind = EffectAwaitAgent ∧ x.owe.task = t.id ∧
      x.owe.place = q ∧ x.owe.reason = start.reason ∧
      ∀ z, cmp z w = .eq → z.since = w.since ∧ z.task = w.task ∧ z.episode = w.episode := by
  unfold Workflow.waitMember
  simp only [Id.run_pure]
  dsimp only [emit]
  refine ⟨_, _, _, _, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, ?_⟩
  intro z h
  simp only [Ordering.then_eq_eq, Std.compare_eq_iff_eq] at h
  exact h

theorem MemberWrites.waitMember {q : Int64} {a b : Stepping} (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) (h : MemberKeeps t.id q a b) :
    MemberWrites t.id q a (Workflow.waitMember b t q step start since) := by
  have hm := MemberKeeps.mootAgentMember Core.EntrySuperseded h
  obtain ⟨w, cmp, x, y, hr, ho, hw, he, hwt, hwp, hxi, -, -, -, -, hc⟩ := waitMember_lists b t q step start since
  obtain ⟨m0, h0⟩ := hm.effects
  have hE : (Workflow.waitMember b t q step start since).effects = a.effects ++ (m0 ++ [x] ++ [y]) := by
    rw [he, h0]
    simp only [List.append_assoc]
  refine ⟨⟨_, hE⟩, fun x' hx p r => ?_, fun o ho' hn => ?_, fun o ho' hn => ?_, fun z hz hn => ?_,
    fun z hz hzt hzp => ?_⟩
  · rw [hr]; exact hm.rows x' hx p r
  · rw [ho]; exact hm.owedOut o ho' hn
  · rw [ho] at ho'; exact hm.owedIn o ho' hn
  · rw [hw]
    refine mem_put_of_mem (hm.waiters z hz (Or.inl hn)) fun hce => hn ?_
    rw [(hc z hce).2.1, hwt]
  · rw [hw]
    by_cases hce : cmp z w = .eq
    · obtain ⟨-, -, h3⟩ := hc z hce
      exact Or.inr ⟨w, mem_put_self _ _ _, hwt, hwp, h3.symm, _, hE, x, by simp, hxi⟩
    · exact Or.inl (mem_put_of_mem (hm.waiters z hz (Or.inr hzp)) hce)

set_option maxHeartbeats 1000000 in
/-- A member's entry, at a step place, of a member that stands in a group (`grouped_member`), as `enterMembers`
calls it: `MemberWrites` of its task at its place (`Rows.EnterExact.enterMember_cases`: its acceptance, its busy
block, or its ready entry, `enterReady_eq`). -/
theorem memberWrites_enterMember (b : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (hp : isStepPlace t p = true) (hg : grouped { t with «at» := p } = true) :
    MemberWrites t.id p b (Workflow.enterMember b t p mb c reason told false default) := by
  have h := MemberKeeps.refl t.id p b
  have hm : (stepAt t p).1.phase ≠ Merging := (isStepPlace_eq_true hp).2.2
  rw [Rows.EnterExact.enterMember_cases]
  split
  · let q := mootOwed (mootAgentMember b t.id p Core.EntrySuperseded)
        (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
    simp only [Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    change MemberWrites t.id p b
      (emit (tellEnded { clearSignOff q (memberView t p) with s.runs := _ } told) _).2
    exact MemberKeeps.writes (by dsimp only [q]; member_keeps h)
  · split
    · unfold Rows.EnterExact.memberBusyBlock
      simp only [memberView]
      exact MemberWrites.tellEnded _ (MemberWrites.waitMember _ _ _ _ (by member_keeps h))
    · rw [Rows.EnterExact.enterReady_eq _ _ _ _ _ _ _ _ hm]
      unfold Rows.EnterExact.readyTail
      simp only [memberView, hg, ↓reduceIte]
      split
      all_goals exact MemberKeeps.writes (by member_keeps h)

/-- What the members' entries of task `id` keep of every other task: its rows, its owed starts and its held starts. -/
structure OthersKept (id : String) (a b : Stepping) : Prop where
  rows : ∀ x, x ≠ id → ∀ p r, rowOf b.s.rows x p r = rowOf a.s.rows x p r
  owedOut : ∀ o ∈ a.s.owed, o.task ≠ id → o ∈ b.s.owed
  owedIn : ∀ o ∈ b.s.owed, o.task ≠ id → o ∈ a.s.owed
  waiters : ∀ w ∈ a.s.agentWaiters, w.task ≠ id → w ∈ b.s.agentWaiters

theorem OthersKept.refl (id : String) (a : Stepping) : OthersKept id a a :=
  ⟨fun _ _ _ _ => rfl, fun _ h _ => h, fun _ h _ => h, fun _ h _ => h⟩

theorem OthersKept.trans {id : String} {a b c : Stepping} (h1 : OthersKept id a b) (h2 : OthersKept id b c) :
    OthersKept id a c :=
  ⟨fun x hx p r => (h2.rows x hx p r).trans (h1.rows x hx p r),
    fun o ho hn => h2.owedOut o (h1.owedOut o ho hn) hn,
    fun o ho hn => h1.owedIn o (h2.owedIn o ho hn) hn,
    fun w hw hn => h2.waiters w (h1.waiters w hw hn) hn⟩

theorem MemberWrites.othersKept {id : String} {q : Int64} {a b : Stepping} (h : MemberWrites id q a b) :
    OthersKept id a b :=
  ⟨h.rows, fun o ho hn => h.owedOut o ho (Or.inl hn), h.owedIn, h.others⟩

theorem othersKept_mootAgentTask (X : Stepping) (id : String) (by_ : Core.Withdrawal) :
    OthersKept id X (mootAgentTask X id by_) := by
  rw [mootAgentTask_spec]
  refine ⟨fun _ _ _ _ => rfl, fun _ h _ => h, fun _ h _ => h, fun w hw hn => ?_⟩
  exact List.mem_filter.2 ⟨hw, by simpa using hn⟩

/-- The members' entries, each at a step place and standing in a group, keep every other task. -/
theorem enterMembers_others (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice),
      (∀ q ∈ ps, isStepPlace t q = true ∧ grouped { t with «at» := q } = true) →
      OthersKept t.id st (enterMembers st t mb c reason ps told)
  | [], st, _, _ => OthersKept.refl _ st
  | p :: ps, st, told, hps => by
    simp only [enterMembers]
    exact (memberWrites_enterMember st t p mb c reason told (hps p List.mem_cons_self).1
      (hps p List.mem_cons_self).2).othersKept.trans
      (enterMembers_others t mb c reason ps _ default (fun q hq => hps q (List.mem_cons_of_mem _ hq)))

/-- The members' entries only add effects. -/
theorem enterMembers_effects (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ps : List Int64) (st : Stepping)
    (told : Notice) (hp : ∀ q ∈ ps, isStepPlace t q = true) :
    ∃ m, (enterMembers st t mb c reason ps told).effects = st.effects ++ m :=
  (WriteShape.enterMembers t mb c reason ps st told (WriteShape.refl st 0 t) hp).2.2.2

/-! ### The start of the group's first member

The group's first member stands at the task's place. Its entry owes its start there, or holds it for its agent there
(`enterMember_starts`). A later member keeps that owed start (`MemberWrites.owedOut`: it withdraws owed starts at its
own place alone). A later member's own held start, put in the agent queue, replaces the first member's only where the
queue's order equates the two, which needs the two `await_agent` effects to have one id; where the effects the members
emit have distinct ids, the first member's held start stays (`enterMembers_head`). -/

/-- A ready start's entry owes the start it names. -/
theorem ready_owed (X : Stepping) (kind : EffectKind) (o : Owe) (u : Task) (step : LineStep) (claim : String)
    (n : Notice) :
    ∃ o' ∈ (Workflow.tellEnded (Workflow.rememberRunningAgent (Workflow.owe X kind o) u step claim) n).s.owed,
      o'.task = o.task ∧ o'.place = o.place ∧ o'.role = o.role := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq (Workflow.owe X kind o) u step claim
  rw [tellEnded_spec, hra, owe_eq]
  exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl, rfl⟩

/-- A ready start's entry emits the start it names. -/
theorem ready_effect (X : Stepping) (kind : EffectKind) (o : Owe) (u : Task) (step : LineStep) (claim : String)
    (n : Notice) :
    ∃ g ∈ (Workflow.tellEnded (Workflow.rememberRunningAgent (Workflow.owe X kind o) u step claim) n).effects,
      (g.kind = kind ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = o.task ∧ g.owe.place = o.place ∧
        g.owe.reason = o.reason := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq (Workflow.owe X kind o) u step claim
  rw [tellEnded_spec, hra, owe_eq]
  exact ⟨_, List.mem_append_left _ (List.mem_append_right _ List.mem_cons_self), Or.inl rfl, rfl, rfl, rfl⟩

/-- A member's wait, then the notice told: the member's start held at its place, with the episode of an
`await_agent` it appends, which it emits. -/
theorem told_waitMember_starts {a b : Stepping} (t : Task) (q : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) (n : Notice) (role : String) (h : MemberKeeps t.id q a b) :
    ((∃ o ∈ (Workflow.tellEnded (Workflow.waitMember b t q step start since) n).s.owed,
        o.task = t.id ∧ o.place = q ∧ o.role = role) ∨
      ∃ w ∈ (Workflow.tellEnded (Workflow.waitMember b t q step start since) n).s.agentWaiters,
        w.task = t.id ∧ w.place = q ∧
          ∃ m, (Workflow.tellEnded (Workflow.waitMember b t q step start since) n).effects = a.effects ++ m ∧
            ∃ f ∈ m, f.id = w.episode) ∧
    ∃ g ∈ (Workflow.tellEnded (Workflow.waitMember b t q step start since) n).effects,
      (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = t.id ∧ g.owe.place = q ∧
        g.owe.reason = start.reason := by
  have hm := MemberKeeps.mootAgentMember Core.EntrySuperseded h
  obtain ⟨w, cmp, x, y, -, -, hw, he, hwt, hwp, hxi, hxk, hxt, hxp, hxr, -⟩ :=
    waitMember_lists b t q step start since
  obtain ⟨m0, h0⟩ := hm.effects
  rw [tellEnded_spec]
  refine ⟨Or.inr ⟨w, by rw [hw]; exact mem_put_self _ _ _, hwt, hwp,
    m0 ++ [x] ++ [y] ++ toldAt n ((Workflow.waitMember b t q step start since).s.lastEffect + 1), ?_, x,
    by simp, hxi⟩, x, ?_, Or.inr hxk, hxt, hxp, hxr⟩
  · show (Workflow.waitMember b t q step start since).effects ++
      toldAt n ((Workflow.waitMember b t q step start since).s.lastEffect + 1) = _
    rw [he, h0]
    simp only [List.append_assoc]
  · show x ∈ (Workflow.waitMember b t q step start since).effects ++ _
    rw [he]
    simp

set_option maxHeartbeats 1000000 in
/-- A member's entry, at a step place that is not the acceptance, of a member that stands in a group: its start owed
at its place, or held for its agent there with the episode of an effect it appends; and the start's effect. -/
theorem enterMember_starts (b : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (hp : isStepPlace t p = true) (hg : grouped { t with «at» := p } = true)
    (ha : (stepAt t p).1.phase ≠ Accepting) :
    ((∃ o ∈ (Workflow.enterMember b t p mb c reason told false default).s.owed,
        o.task = t.id ∧ o.place = p ∧ o.role = (stepAt t p).1.role) ∨
      ∃ w ∈ (Workflow.enterMember b t p mb c reason told false default).s.agentWaiters,
        w.task = t.id ∧ w.place = p ∧
          ∃ m, (Workflow.enterMember b t p mb c reason told false default).effects = b.effects ++ m ∧
            ∃ f ∈ m, f.id = w.episode) ∧
    ∃ g ∈ (Workflow.enterMember b t p mb c reason told false default).effects,
      (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = t.id ∧ g.owe.place = p ∧
        g.owe.reason = reason := by
  have h := MemberKeeps.refl t.id p b
  have hm : (stepAt t p).1.phase ≠ Merging := (isStepPlace_eq_true hp).2.2
  have ha' : ((stepAt t p).1.phase == Accepting) = false := by simpa using ha
  rw [Rows.EnterExact.enterMember_cases]
  simp only [ha', Bool.false_eq_true, ↓reduceIte]
  split
  · unfold Rows.EnterExact.memberBusyBlock
    simp only [memberView]
    exact told_waitMember_starts _ _ _ _ _ _ _ (by member_keeps h)
  · rw [Rows.EnterExact.enterReady_eq _ _ _ _ _ _ _ _ hm]
    unfold Rows.EnterExact.readyTail
    simp only [memberView, hg, ↓reduceIte]
    split
    all_goals exact ⟨Or.inl (ready_owed _ _ _ _ _ _ _), ready_effect _ _ _ _ _ _ _⟩

/-- The start of `id` at `place` of role `role` owed, or held for its agent at `place`, its episode the id of an
effect after `M`'s. -/
def HeadStands (id : String) (place : Int64) (role : String) (M b : Stepping) : Prop :=
  (∃ o ∈ b.s.owed, o.task = id ∧ o.place = place ∧ o.role = role) ∨
    ∃ w ∈ b.s.agentWaiters, w.task = id ∧ w.place = place ∧
      ∃ m, b.effects = M.effects ++ m ∧ ∃ f ∈ m, f.id = w.episode

/-- A later member's entry keeps the first member's start, where the effects after `M` have distinct ids. -/
theorem HeadStands.member {id : String} {place q : Int64} {role : String} {M a b G : Stepping}
    (h : HeadStands id place role M a) (hq : q ≠ place) (hw : MemberWrites id q a b)
    (hbG : ∃ k, G.effects = b.effects ++ k)
    (hd : ∃ m, G.effects = M.effects ++ m ∧ m.Pairwise (fun f g => f.id ≠ g.id)) :
    HeadStands id place role M b := by
  rcases h with ⟨o, ho, h1, h2, h3⟩ | ⟨w, hw', h1, h2, m1, hm1, f, hf, hfi⟩
  · exact Or.inl ⟨o, hw.owedOut o ho (Or.inr (by rw [h2]; exact Ne.symm hq)), h1, h2, h3⟩
  · rcases hw.own w hw' h1 (by rw [h2]; exact Ne.symm hq) with hk | ⟨w', hw'', -, -, e3, m2, hm2, f', hf', hfi'⟩
    · obtain ⟨m2, hm2⟩ := hw.effects
      exact Or.inr ⟨w, hk, h1, h2, m1 ++ m2, by rw [hm2, hm1, List.append_assoc], f, List.mem_append_left _ hf, hfi⟩
    · exfalso
      obtain ⟨k, hk⟩ := hbG
      obtain ⟨mG, hmG, hp⟩ := hd
      have he : mG = m1 ++ (m2 ++ k) := by
        rw [hk, hm2, hm1, List.append_assoc, List.append_assoc] at hmG
        exact (List.append_cancel_left hmG).symm
      rw [he] at hp
      exact (List.pairwise_append.1 hp).2.2 f hf f' (List.mem_append_left _ hf')
        (hfi.trans (e3.symm.trans hfi'.symm))

theorem enterMembers_stands (t : Task) (mb : Bool) (c : Handoff) (reason : String) (place : Int64) (role : String)
    (M G : Stepping) :
    ∀ (rest : List Int64) (st : Stepping) (told : Notice), HeadStands t.id place role M st → place ∉ rest →
      (∀ q ∈ rest, isStepPlace t q = true ∧ grouped { t with «at» := q } = true) →
      (∃ k, G.effects = (enterMembers st t mb c reason rest told).effects ++ k) →
      (∃ m, G.effects = M.effects ++ m ∧ m.Pairwise (fun f g => f.id ≠ g.id)) →
      HeadStands t.id place role M (enterMembers st t mb c reason rest told)
  | [], _, _, h, _, _, _, _ => h
  | q :: rest, st, told, h, hp, hps, hG, hd => by
    simp only [enterMembers] at hG ⊢
    have hq : q ≠ place := fun he => hp (by rw [he]; exact List.mem_cons_self)
    have hw := memberWrites_enterMember st t q mb c reason told (hps q List.mem_cons_self).1
      (hps q List.mem_cons_self).2
    have hmem : ∀ x ∈ rest, isStepPlace t x = true ∧ grouped { t with «at» := x } = true :=
      fun x hx => hps x (List.mem_cons_of_mem _ hx)
    refine enterMembers_stands t mb c reason place role M G rest _ default ?_
      (fun hr => hp (List.mem_cons_of_mem _ hr)) hmem hG hd
    obtain ⟨k1, hk1⟩ := enterMembers_effects t mb c reason rest
      (Workflow.enterMember st t q mb c reason told false default) default (fun x hx => (hmem x hx).1)
    obtain ⟨k, hk⟩ := hG
    exact h.member hq hw ⟨k1 ++ k, by rw [hk, hk1, List.append_assoc]⟩ hd

/-- The members' entries of a group from the task's place, where the effects they emit have distinct ids: the first
member's start owed at the task's place, or held for its agent there; and its effect. -/
theorem enterMembers_head (M : Stepping) (W : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (hs : isStepPlace W W.«at» = true) (hg : grouped W = true) (ha : (stepAt W W.«at»).1.phase ≠ Accepting)
    (hd : ∃ m, (enterMembers M W mb c reason (groupOf W) n).effects = M.effects ++ m ∧
      m.Pairwise (fun f g => f.id ≠ g.id)) :
    ((∃ o ∈ (enterMembers M W mb c reason (groupOf W) n).s.owed,
        o.task = W.id ∧ o.place = W.«at» ∧ o.role = (stepAt W W.«at»).1.role) ∨
      ∃ w ∈ (enterMembers M W mb c reason (groupOf W) n).s.agentWaiters, w.task = W.id ∧ w.place = W.«at») ∧
    ∃ g ∈ (enterMembers M W mb c reason (groupOf W) n).effects,
      (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = W.id ∧ g.owe.place = W.«at» ∧
        g.owe.reason = reason := by
  have hmem : ∀ q ∈ groupOf W, isStepPlace W q = true ∧ grouped { W with «at» := q } = true :=
    fun q hq => ⟨mem_groupOf_isStepPlace hs hq, HandGroup.grouped_member hs hg hq⟩
  have hgo : groupOf W = W.«at» :: groupAfter W W.«at» := by
    unfold groupOf
    simp only [hs, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  have hnd : (W.«at» :: groupAfter W W.«at»).Nodup := hgo ▸ groupOf_nodup W
  have hn : W.«at» ∉ groupAfter W W.«at» := (List.nodup_cons.1 hnd).1
  rw [hgo] at hmem hd ⊢
  simp only [enterMembers] at hd ⊢
  have hst := enterMember_starts M W W.«at» mb c reason n (hmem _ List.mem_cons_self).1
    (hmem _ List.mem_cons_self).2 ha
  generalize Workflow.enterMember M W W.«at» mb c reason n false default = E at hst hd ⊢
  obtain ⟨hs0, g, hgE, hgk⟩ := hst
  have hrest : ∀ q ∈ groupAfter W W.«at», isStepPlace W q = true ∧ grouped { W with «at» := q } = true :=
    fun q hq => hmem q (List.mem_cons_of_mem _ hq)
  have h0 : HeadStands W.id W.«at» (stepAt W W.«at»).1.role M E := hs0
  have hfin := enterMembers_stands W mb c reason W.«at» (stepAt W W.«at»).1.role M
    (enterMembers E W mb c reason (groupAfter W W.«at») default) (groupAfter W W.«at») E default h0 hn hrest
    ⟨[], (List.append_nil _).symm⟩ hd
  obtain ⟨k, hk⟩ := enterMembers_effects W mb c reason (groupAfter W W.«at») E default (fun q hq => (hrest q hq).1)
  refine ⟨?_, g, by rw [hk]; exact List.mem_append_left _ hgE, hgk⟩
  rcases hfin with ho | ⟨w, hw, h1, h2, -⟩
  · exact Or.inl ho
  · exact Or.inr ⟨w, hw, h1, h2⟩

/-- Effects numbered one after another (`Numbered`), each with an id above 0, have distinct ids: the first id above
0 puts the last id before them at or above 0, and then none wraps (`room_of_positive`). -/
theorem numbered_pairwise {L : Int64} {m : List Effect} (h : Rows.EnterExact.Numbered L m)
    (hp : ∀ e ∈ m, 0 < e.id) : m.Pairwise (fun f g => f.id ≠ g.id) := by
  rcases m with _ | ⟨e0, rest⟩
  · exact List.Pairwise.nil
  have hid : e0.id = L + 1 := h 0 (by simp)
  have h0 : 0 ≤ L.toInt := by
    have hpos := Int64.lt_iff_toInt_lt.1 (hp e0 List.mem_cons_self)
    rw [hid] at hpos
    simp only [Int64.toInt_zero] at hpos
    rcases toInt_add_one_cases L with h2 | ⟨-, h2⟩ <;> omega
  have hb := Rows.EnterExact.room_of_positive h0 h hp
  rw [List.pairwise_iff_getElem]
  intro i j hi hj hij he
  have e1 := h i hi
  have e2 := h j hj
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some] at e1
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some] at e2
  have t1 := Rows.EnterExact.toInt_add_ofNat L (i + 1) h0 (by omega)
  have t2 := Rows.EnterExact.toInt_add_ofNat L (j + 1) h0 (by omega)
  have he' := congrArg Int64.toInt (e1.symm.trans (he.trans e2))
  rw [t1, t2] at he'
  omega

/-- The members' entries of a group from the task's place, from `M`, which only minted ids after `A` (`Mints`), where
every effect after `A`'s has an id above 0 (CHECK 2026-12-21 03:16Z, the episode wrap): the first member's start owed
at the task's place, or held for its agent there (`enterMembers_head`: the members' effects have distinct ids,
`numbered_pairwise`); and its effect. -/
theorem enterMembers_headOf (A M : Stepping) (W : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (hA : Rows.EnterExact.Mints A M) (hs : isStepPlace W W.«at» = true) (hg : grouped W = true)
    (ha : (stepAt W W.«at»).1.phase ≠ Accepting)
    (hp : ∀ e ∈ (enterMembers M W mb c reason (groupOf W) n).effects.drop A.effects.length, 0 < e.id) :
    ((∃ o ∈ (enterMembers M W mb c reason (groupOf W) n).s.owed,
        o.task = W.id ∧ o.place = W.«at» ∧ o.role = (stepAt W W.«at»).1.role) ∨
      ∃ w ∈ (enterMembers M W mb c reason (groupOf W) n).s.agentWaiters, w.task = W.id ∧ w.place = W.«at») ∧
    ∃ g ∈ (enterMembers M W mb c reason (groupOf W) n).effects,
      (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = W.id ∧ g.owe.place = W.«at» ∧
        g.owe.reason = reason := by
  refine enterMembers_head M W mb c reason n hs hg ha ?_
  obtain ⟨more, e1, -, i1, -⟩ := Rows.EnterExact.mints_enterMembers W mb c reason (groupOf W) M n
    (fun q hq => (isStepPlace_eq_true (mem_groupOf_isStepPlace hs hq)).2.2)
  obtain ⟨k, hk, -⟩ := hA
  refine ⟨more, e1, numbered_pairwise i1 fun e he => hp e ?_⟩
  rw [e1, hk, List.append_assoc, List.drop_left]
  exact List.mem_append_right _ he

/-- Retiring a group's old runs uses the same effect allocator as its entry. -/
theorem endGroupEntryRuns_mints (st : Stepping) (t : Task) (last : Int64) :
    Rows.EnterExact.Mints st (endGroupEntryRuns st t last) := by
  have one (x : Stepping) (r : OpenRun) :
      Rows.EnterExact.Mints x (endUnnamedGroupRun st.effects.length x r) := by
    unfold endUnnamedGroupRun
    split
    · exact Rows.EnterExact.mints_refl _
    · unfold endRunStopped
      dsimp only
      by_cases hr : 0 < r.entry
      · simp only [hr, ↓reduceIte]
        exact Rows.EnterExact.mints_trans (Rows.EnterExact.mints_mootOwed x _ _) (Rows.EnterExact.mints_emit _ _)
      · simp only [hr, ↓reduceIte]
        exact Rows.EnterExact.mints_emit _ _
  have walk : ∀ (runs : List OpenRun) (x : Stepping),
      Rows.EnterExact.Mints x (runs.foldl (endUnnamedGroupRun st.effects.length) x) := by
    intro runs
    induction runs with
    | nil => exact Rows.EnterExact.mints_refl
    | cons r rs ih =>
      intro x
      rw [List.foldl_cons]
      exact Rows.EnterExact.mints_trans (one x r) (ih _)
  unfold endGroupEntryRuns
  dsimp only
  exact Rows.EnterExact.mints_trans (walk _ st) (Rows.EnterExact.mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩)

/-- info: 'Workflow.SettleAttest.endGroupEntryRuns_mints' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endGroupEntryRuns_mints

private theorem endUnnamedGroupRun_others (n : Nat) (b : Stepping) (r : OpenRun) :
    OthersKept r.task b (endUnnamedGroupRun n b r) := by
  unfold endUnnamedGroupRun
  split
  · exact OthersKept.refl _ _
  · unfold endRunStopped
    by_cases he : 0 < r.entry
    · simp only [he, ↓reduceIte]
      rw [mootOwed_eq]
      refine ⟨fun _ _ _ _ => rfl, ?_, ?_, fun _ hw _ => hw⟩
      · intro o ho hn
        exact List.mem_filter.mpr ⟨ho, by simp [hn]⟩
      · intro o ho _
        exact (List.mem_filter.mp ho).1
    · simp only [he, ↓reduceIte]
      exact ⟨fun _ _ _ _ => rfl, fun _ ho _ => ho, fun _ ho _ => ho, fun _ hw _ => hw⟩

private theorem endGroupEntryRuns_others (b : Stepping) (t : Task) (last : Int64) :
    OthersKept t.id b (endGroupEntryRuns b t last) := by
  have walk : ∀ (rs : List OpenRun) (x : Stepping), (∀ r ∈ rs, r.task = t.id) →
      OthersKept t.id x (rs.foldl (endUnnamedGroupRun b.effects.length) x) := by
    intro rs
    induction rs with
    | nil => exact fun x _ => OthersKept.refl _ x
    | cons r rs ih =>
      intro x hr
      rw [List.foldl_cons]
      have h := endUnnamedGroupRun_others b.effects.length x r
      rw [hr r List.mem_cons_self] at h
      exact h.trans (ih _ (fun u hu => hr u (List.mem_cons_of_mem _ hu)))
  let over := fun r : OpenRun =>
    r.task == t.id && r.generation == b.s.generation && groupStart t <= r.place && r.place <= last
  have h := walk (b.s.openRuns.filter over) b (fun r hr => by
    have hf := (List.mem_filter.mp hr).2
    simp only [over, Bool.and_eq_true, beq_iff_eq] at hf
    exact hf.1.1.1)
  exact ⟨h.rows, h.owedOut, h.owedIn, h.waiters⟩

private theorem groupPrepared_mints (B : Stepping) (i : Nat) (T' : Task) :
    Rows.EnterExact.Mints B (groupPrepared B i T') := by
  let waiting := if HoldPoint T' then { T' with retroHeldTold := [] } else T'
  have h := endGroupEntryRuns_mints (groupRetireInput B i T' waiting) waiting ((groupOf waiting).getLastD waiting.«at»)
  exact Rows.EnterExact.mints_trans (Rows.EnterExact.mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩)
    (Rows.EnterExact.mints_trans h (Rows.EnterExact.mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩))

/-- A group's entry (`enterGroup`) from `st`, which only minted ids after `A`, at a step place of a group that is not
the acceptance, where every effect after `A`'s has an id above 0: the task's start owed at its place, or held for its
agent there; and its effect, with the entry's reason. -/
theorem enterGroup_head (A st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (hA : Rows.EnterExact.Mints A st) (hg : (grouped t && isStepPlace t t.«at») = true)
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting)
    (hp : ∀ e ∈ (enterGroup st t mb c reason n).effects.drop A.effects.length, 0 < e.id) :
    ((∃ o ∈ (enterGroup st t mb c reason n).s.owed, o.task = t.id ∧ o.place = t.«at») ∨
      ∃ w ∈ (enterGroup st t mb c reason n).s.agentWaiters, w.task = t.id ∧ w.place = t.«at») ∧
    ∃ g ∈ (enterGroup st t mb c reason n).effects,
      (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = t.id ∧ g.owe.place = t.«at» ∧
        g.owe.reason = reason := by
  have hs : isStepPlace ({ t with groupTaken := [], groupReturnTo := 0 } : Task) t.«at» = true :=
    (isStepPlace_congr (u := { t with groupTaken := [], groupReturnTo := 0 }) (t := t) rfl t.«at»).trans
      (Bool.and_eq_true_iff.mp hg).2
  have hgr : grouped ({ t with groupTaken := [], groupReturnTo := 0 } : Task) = true := by
    rw [grouped_congr (u := { t with groupTaken := [], groupReturnTo := 0 }) (t := t) rfl rfl]
    exact (Bool.and_eq_true_iff.mp hg).1
  have hst : stepAt ({ t with groupTaken := [], groupReturnTo := 0 } : Task) t.«at» = stepAt t t.«at» :=
    stepAt_congr rfl _
  let t' : Task := { t with groupTaken := [], groupReturnTo := 0 }
  let R := endGroupEntryRuns st t ((groupOf t).getLastD t.«at»)
  let st' : Stepping := { R with s.tasks := putTask R.s.tasks (taskIndex R.s.tasks t.id).1 t' }
  have hplaces : groupOf t' = groupOf t := groupOf_congr rfl rfl
  have he : enterGroup st t mb c reason n =
      enterMembers (mootAgentTask st' t.id Core.EntrySuperseded) t' mb c reason (groupOf t') n := by
    rw [hplaces] <;> rfl
  rw [he] at hp ⊢
  have hR := endGroupEntryRuns_mints st t ((groupOf t).getLastD t.«at»)
  have hM : Rows.EnterExact.Mints A (mootAgentTask st' t.id Core.EntrySuperseded) :=
    Rows.EnterExact.mints_trans (Rows.EnterExact.mints_trans hA hR) (Rows.EnterExact.mints_trans
      (Rows.EnterExact.mints_same rfl rfl fun w hw => ⟨w, hw, rfl⟩) (Rows.EnterExact.mints_mootAgentTask _ _ _))
  have key := enterMembers_headOf A _ { t with groupTaken := [], groupReturnTo := 0 } mb c reason n hM hs hgr
    (by rw [hst]; exact ha) hp
  obtain ⟨h1, g, hgm, k1, k2, k3, k4⟩ := key
  refine ⟨?_, g, hgm, k1, k2, k3, k4⟩
  rcases h1 with ⟨o, ho, e1, e2, -⟩ | ⟨w, hw, e1, e2⟩
  · exact Or.inl ⟨o, ho, e1, e2⟩
  · exact Or.inr ⟨w, hw, e1, e2⟩

/-! ### The group's entry, as `Entry` states it -/

theorem groupEntry_tasks (B : Stepping) (i : Nat) (T' : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (hs : isStepPlace (groupWaiting T') (groupWaiting T').«at» = true) :
    (groupEntry B i T' mb c reason ended).s.tasks = B.s.tasks.set i (groupWaiting T') := by
  unfold groupEntry
  rw [Rows.enterMembers_tasks _ mb c reason _ _ ended (fun p hp => mem_groupOf_isStepPlace hs hp),
    SettleFrame.mootAgentTask_tasks]

theorem groupEntry_shape (B : Stepping) (i : Nat) (T' : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (hs : isStepPlace (groupWaiting T') (groupWaiting T').«at» = true) :
    WriteShape B (groupEntry B i T' mb c reason ended) i (groupWaiting T') := by
  unfold groupEntry
  let q := groupPrepared B i T'
  let waiting := if HoldPoint T' then { T' with retroHeldTold := [] } else T'
  have hf := Rows.endGroupEntryRuns_frame (groupRetireInput B i T' waiting) waiting
    ((groupOf waiting).getLastD waiting.«at»)
  have hq : WriteShape B q i (groupWaiting T') :=
    ⟨congrArg (·.s.applied) hf.stepping, congrArg (·.s.movedAt) hf.stepping,
      Or.inr ⟨groupWaiting T', rfl, rfl, rfl, rfl⟩, hf.append⟩
  exact WriteShape.enterMembers _ mb c reason _ _ _
    (WriteShape.mootAgentTask _ _ hq) (fun p hp => mem_groupOf_isStepPlace hs hp)

theorem groupEntry_others (B : Stepping) (i : Nat) (T' : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (hg : (grouped T' && isStepPlace T' T'.«at») = true) :
    OthersKept T'.id B (groupEntry B i T' mb c reason ended) := by
  have hs := groupWaiting_stepPlace hg
  have hgw := groupWaiting_grouped hg
  let q := groupPrepared B i T'
  let waiting := if HoldPoint T' then { T' with retroHeldTold := [] } else T'
  have hid : waiting.id = T'.id := by
    dsimp only [waiting]
    split <;> rfl
  have hR := endGroupEntryRuns_others (groupRetireInput B i T' waiting) waiting
    ((groupOf waiting).getLastD waiting.«at»)
  rw [hid] at hR
  have h1 : OthersKept T'.id B q := by
    exact ⟨fun x hx p r => (hR.rows x hx p r).trans (rowOf_clearSignOff_other B T' x hx p r),
      hR.owedOut, hR.owedIn, hR.waiters⟩
  have h2 := enterMembers_others (groupWaiting T') mb c reason (groupOf (groupWaiting T'))
    (mootAgentTask q T'.id Core.EntrySuperseded) ended
    (fun q hq => ⟨mem_groupOf_isStepPlace hs hq, HandGroup.grouped_member hs hgw hq⟩)
  rw [groupWaiting_id] at h2
  exact (h1.trans (othersKept_mootAgentTask _ _ _)).trans h2

/-- The group's entry puts the entered task, as the entry waits it with its group's take cleared, at its index, and
writes no other task. -/
theorem entry_group_tasks {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) :
    (retroHoldOf B.s T').2 = false → childrenHold B T' ended.phase = false →
      (grouped T' && isStepPlace T' T'.«at») = true → s'.tasks = B.s.tasks.set i (groupWaiting T') := by
  intro hh hc hg
  rw [(entry_group h hh hc hg).1]
  exact groupEntry_tasks B i T' mb c reason ended (groupWaiting_stepPlace hg)

/-- The group's entry keeps whether the plan attests. -/
theorem entry_group_attests {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) :
    (retroHoldOf B.s T').2 = false → childrenHold B T' ended.phase = false →
      (grouped T' && isStepPlace T' T'.«at») = true → s'.attests = B.s.attests := by
  intro hh hc hg
  rw [(entry_group h hh hc hg).1]
  show (groupEntry B i T' mb c reason ended).s.attests = _
  unfold groupEntry
  rw [enterMembers_attests, mootAgentTask_attests]
  exact Rows.endGroupEntryRuns_attests _ _ _

/-- The group's entry only adds effects to its stepping's. -/
theorem entry_group_effects {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) :
    (retroHoldOf B.s T').2 = false → childrenHold B T' ended.phase = false →
      (grouped T' && isStepPlace T' T'.«at») = true → ∃ m, effs = B.effects ++ m := by
  intro hh hc hg
  obtain ⟨-, he⟩ := entry_group h hh hc hg
  obtain ⟨-, -, -, m, hm⟩ := groupEntry_shape B i T' mb c reason ended (groupWaiting_stepPlace hg)
  exact ⟨m ++ stamped (groupEntry B i T' mb c reason ended).s.lastEffect suffix, by rw [he, hm, List.append_assoc]⟩

/-- The group's entry keeps the rows of every other task. -/
theorem entry_group_rows {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) :
    (retroHoldOf B.s T').2 = false → childrenHold B T' ended.phase = false →
      (grouped T' && isStepPlace T' T'.«at») = true →
      ∀ x, x ≠ T'.id → ∀ p r, rowOf s'.rows x p r = rowOf B.s.rows x p r := by
  intro hh hc hg
  rw [(entry_group h hh hc hg).1]
  exact (groupEntry_others B i T' mb c reason ended hg).rows

/-- The group's entry keeps every owed start of another task, and owes none. -/
theorem entry_group_owed {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) :
    (retroHoldOf B.s T').2 = false → childrenHold B T' ended.phase = false →
      (grouped T' && isStepPlace T' T'.«at») = true → ∀ o : Owed, o.task ≠ T'.id → (o ∈ s'.owed ↔ o ∈ B.s.owed) := by
  intro hh hc hg
  rw [(entry_group h hh hc hg).1]
  have hk := groupEntry_others B i T' mb c reason ended hg
  exact fun o hn => ⟨fun ho => hk.owedIn o ho hn, fun ho => hk.owedOut o ho hn⟩

/-- The group's entry keeps every held start of another task. -/
theorem entry_group_waiters {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) :
    (retroHoldOf B.s T').2 = false → childrenHold B T' ended.phase = false →
      (grouped T' && isStepPlace T' T'.«at») = true →
      ∀ w ∈ B.s.agentWaiters, w.task ≠ T'.id → w ∈ s'.agentWaiters := by
  intro hh hc hg
  rw [(entry_group h hh hc hg).1]
  exact (groupEntry_others B i T' mb c reason ended hg).waiters

/-- The group's entry, at a step that is not the acceptance, where every effect it appends has an id above 0: the
entered task's start owed at its place, or held for its agent there (`enterMembers_headOf`); and the first member's
effect, with the entry's reason. -/
theorem entry_group_start {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) (hh : (retroHoldOf B.s T').2 = false)
    (hc : childrenHold B T' ended.phase = false) (hg : (grouped T' && isStepPlace T' T'.«at») = true)
    (ha : (stepAt T' T'.«at»).1.phase ≠ Accepting) (hp : ∀ e ∈ effs.drop B.effects.length, 0 < e.id) :
    ((∃ o ∈ s'.owed, o.task = T'.id ∧ o.place = T'.«at» ∧ o.role = (stepAt T' T'.«at»).1.role) ∨
      ∃ w ∈ s'.agentWaiters, w.task = T'.id ∧ w.place = T'.«at») ∧
    ∃ g ∈ effs, (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = T'.id ∧
      g.owe.place = T'.«at» ∧ g.owe.reason = reason := by
  obtain ⟨hs', he⟩ := entry_group h hh hc hg
  have hst : stepAt (groupWaiting T') (groupWaiting T').«at» = stepAt T' T'.«at» := by
    rw [stepAt_congr (groupWaiting_line T'), groupWaiting_at]
  let q := groupPrepared B i T'
  have hM : Rows.EnterExact.Mints B (mootAgentTask q T'.id Core.EntrySuperseded) :=
    Rows.EnterExact.mints_trans (groupPrepared_mints B i T')
      (Rows.EnterExact.mints_mootAgentTask _ _ _)
  have hlen : B.effects.length ≤ (groupEntry B i T' mb c reason ended).effects.length := by
    obtain ⟨m, hm, -⟩ := Rows.EnterExact.mints_trans hM (Rows.EnterExact.mints_enterMembers (groupWaiting T') mb c
      reason (groupOf (groupWaiting T')) _ ended
      (fun q hq => (isStepPlace_eq_true (mem_groupOf_isStepPlace (groupWaiting_stepPlace hg) hq)).2.2))
    show B.effects.length ≤ (enterMembers _ _ _ _ _ _ _).effects.length
    rw [hm, List.length_append]
    omega
  obtain ⟨h1, g, hgm, k1, k2, k3, k4⟩ := enterMembers_headOf B _ (groupWaiting T') mb c reason ended hM
    (groupWaiting_stepPlace hg) (groupWaiting_grouped hg) (by rw [hst]; exact ha)
    (fun e he' => hp e (by rw [he, List.drop_append_of_le_length hlen]; exact List.mem_append_left _ he'))
  subst hs' he
  refine ⟨?_, g, List.mem_append_left _ hgm, k1, k2.trans (groupWaiting_id T'), k3.trans (groupWaiting_at T'), k4⟩
  rcases h1 with ⟨o, ho, e1, e2, e3⟩ | ⟨w, hw, e1, e2⟩
  · exact Or.inl ⟨o, ho, e1.trans (groupWaiting_id T'), e2.trans (groupWaiting_at T'), e3.trans (by rw [hst])⟩
  · exact Or.inr ⟨w, hw, e1.trans (groupWaiting_id T'), e2.trans (groupWaiting_at T')⟩

set_option maxHeartbeats 800000 in
/-- An entry keeps every held start of another task: each case keeps the agent queue, or filters out the entered
task's held starts alone, or puts one of the entered task's, which the queue's order (by since, task and episode)
equates with none of another task. -/
theorem entry_waiters_other {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) :
    ∀ w ∈ B.s.agentWaiters, w.task ≠ T'.id → w ∈ s'.agentWaiters := by
  intro w hw hn
  have hf : w ∈ B.s.agentWaiters.filter (·.task != T'.id) := List.mem_filter.2 ⟨hw, by simpa using hn⟩
  have hput (v : AgentWaiter) (hv : v.task = T'.id) :
      w ∈ put (B.s.agentWaiters.filter (·.task != T'.id)) v (fun a b =>
        (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)) := by
    apply mem_put_of_mem hf
    intro he
    simp only [Ordering.then_eq_eq, Std.compare_eq_iff_eq] at he
    exact hn (he.2.1.trans hv)
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → w ∈ next.agentWaiters → w ∈ s'.agentWaiters :=
    fun ho hm => by rw [ho.1]; exact hm
  have hG := entry_group_waiters h
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, -⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · cases hg : (grouped T' && isStepPlace T' T'.«at»)
      · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
        · exact hout (h3 hh hc hg ha) hw
        · let n := T'.«at»
          let step := (stepAt T' n).1
          let waiting := if HoldPoint T' then { T' with retroHeldTold := [] } else T'
          let working := { B.s with tasks := B.s.tasks.set i waiting }
          let claim := claimOf working T' n
          by_cases hb : AgentBusy working T' step claim
          · exact hout (h4 hh hc hg ha hb) (hput _ rfl)
          · cases ht : (step.phase == Merging && takesMergeAtMove working waiting)
            · cases hm : (step.phase == Merging && waiting.pullState == PullRequestMerged &&
                  waiting.pullMergedIntoIssueBase)
              · exact hout (h7 hh hc hg ha hb ht hm) hf
              · exact hout (h6 hh hc hg ha hb ht hm) hf
            · exact hout (h5 hh hc hg ha hb ht) hf
      · exact hG hh hc hg w hw hn
    · exact hout (h2 hh hc) hw
  · exact hout (h1 hh) hw

theorem rows_forget (st : Stepping) (task : String) : (forgetRunningAgent st task).s.rows = st.s.rows := by
  rw [forgetRunningAgent_spec]

theorem rows_tellEnded (st : Stepping) (n : Notice) : (tellEnded st n).s.rows = st.s.rows := by
  unfold tellEnded
  split <;> rfl

theorem rows_mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.rows = st.s.rows := by
  rw [mootOwed_eq]

theorem rows_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.rows = st.s.rows := by
  obtain ⟨ws, L, m, h⟩ := mootAgentTask_eq st task by_
  rw [h]

set_option maxHeartbeats 600000 in
/-- A move on of task `j` keeps every other task's rows. -/
theorem rowsOf_moveOn (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) {id : String}
    (hid : (st.s.tasks.getD j default).id ≠ id) : RowsOf id st (moveOn st j c n w) := by
  cases hg : st.group
  case some g =>
    rw [moveOn_group st j c n w hg]
    exact RowsOf.of_eq rfl
  obtain ⟨hF, -⟩ := passAttested_frame st j
  have hR := passAttested_rows st j
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  simp only [hg]
  generalize passAttested st j = p at hF hR ⊢
  obtain ⟨held, st1⟩ := p
  dsimp only at hF hR
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    have hl1 : j < st1.s.tasks.length := by rw [hF.1.length]; exact hj
    have hN1 : (st1.s.tasks.map (·.id)).Nodup := by rw [hF.1.2.2.1]; exact hN
    have hid1 : (st1.s.tasks.getD j default).id = (st.s.tasks.getD j default).id := getD_id hF.1.2.2.1 j
    generalize hT : st1.s.tasks.getD j default = T at hid1
    have hMt := (same_mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted).1
    have hMr := rows_mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
    generalize mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted = st2 at hMt hMr ⊢
    have hR2 : st2.s.rows = st.s.rows := hMr.trans hR
    have hl2 : j < st2.s.tasks.length := by rw [hMt]; exact hl1
    have hN2 : (st2.s.tasks.map (·.id)).Nodup := by rw [hMt]; exact hN1
    have hT2 : st2.s.tasks.getD j default = T := by rw [hMt, hT]
    split
    · refine RowsOf.of_eq ?_
      simp only [emit, rows_tellEnded, rows_forget]
      exact hR2
    · have hti : (taskIndex st2.s.tasks ({ T with «at» := T.«at» + 1 } : Task).id).1 = j := by
        show (taskIndex st2.s.tasks T.id).1 = j
        rw [← hT2, taskIndex_nodup hN2 hl2]
      obtain ⟨-, -, -, hE⟩ := enters (B := st2) (i := j) (T' := { T with «at» := T.«at» + 1 })
        (by rw [hT2]) hti hl2 false c "" n
      have hne : id ≠ ({ T with «at» := T.«at» + 1 } : Task).id :=
        fun he => hid (hid1.symm.trans he.symm)
      have hr := entry_rows hE id hne
      refine (RowsOf.of_eq hR2).trans ?_
      intro p r
      rw [emit_eq]
      exact hr p r
  · simp only [↓reduceIte]
    split
    · exact RowsOf.of_eq hR
    · exact RowsOf.of_eq hR

/-- A rejoin of task `j` keeps every other task's rows: it clears the rows of `j`'s entered step alone. -/
theorem rowsOf_rejoin (st : Stepping) (j : Nat) {c : Bool} {id : String} (hid : (st.s.tasks.getD j default).id ≠ id) :
    RowsOf id st (rejoinAttester st j c) := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact RowsOf.refl _ _
  split
  · exact RowsOf.of_eq (by rcases waitVerifying_cases st j with h | ⟨-, h⟩ <;> rw [h] <;> rfl)
  · intro p r
    simp only [emit, clearRejoinedRound_eq, rows_mootOwed]
    refine rowOf_map_fix _ (fun row => ?_) (fun row hr => ?_) p r _
    · split <;> exact ⟨rfl, rfl, rfl⟩
    · have hne : (row.task == (st.s.tasks.getD j default).id) = false := by
        rw [hr]; exact beq_eq_false_iff_ne.mpr (Ne.symm hid)
      simp only [hne, Bool.false_and, Bool.false_eq_true, ↓reduceIte]

theorem rowAt_of {a b : List Row} {id : String} (h : ∀ p r, rowOf b id p r = rowOf a id p r) (p : Int64)
    (r : String) : rowAt b id p r = rowAt a id p r := by
  unfold rowAt
  rw [h]

theorem endingOf_fields (s : State) (t : Task) (p : Phase) (row : Row) (entry : Run) :
    (endingOf s t p row entry).2.task = t.id ∧ (endingOf s t p row entry).2.place = t.«at» ∧
      (endingOf s t p row entry).2.role = (stepAt t t.«at»).1.role ∧ (endingOf s t p row entry).2.claim = row.claim ∧
      (endingOf s t p row entry).2.record = row.record := by
  unfold endingOf
  dsimp only [Id.run, pure, bind]
  split <;> exact ⟨rfl, rfl, rfl, rfl, rfl⟩

theorem endingOf_result (s : State) (t : Task) (p : Phase) (row : Row) (entry : Run) :
    (endingOf s t p row entry).2.result = "" := by
  unfold endingOf
  dsimp only [Id.run, pure, bind]
  split <;> rfl

/-- The run a settle's move on ends is passed: `endingOf` names no result. -/
theorem workedEnd_ending (s : State) (t : Task) (p : Phase) (row : Row) (entry : Run) :
    workedEnd (endingOf s t p row entry).2 = { (endingOf s t p row entry).2 with result := ResultPassed } := by
  simp [workedEnd, endingOf_result]

/-- Outside a member's take, a move of a task waiting for attestation is held at the merge gate or ends its step. -/
theorem moveOn_ends (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < st.s.tasks.length) (hw : (st.s.tasks.getD j default).wait = WaitAttestation)
    (hg : st.group = none) :
    ((passAttested st j).1 = true ∧
      ((moveOn st j c n w).s.tasks.getD j default).wait = WaitAttestation ∧ GateRead (st.s.tasks.getD j default) ∧
      ((st.s.tasks.getD j default).state ≠ TaskPassed →
        ((moveOn st j c n w).s.tasks.getD j default).state ≠ TaskPassed)) ∨
    (passAttested st j).1 = false ∧ ∃ l, (moveOn st j c n w).effects = st.effects ++ l ∧
      ∃ f ∈ l, f.kind = EffectEndStep ∧ f.step = workedEnd w := by
  have hH := (passAttested_frame st j).2
  have hM := passAttested_held_gate st j
  have hG := grows_passAttested st j
  have hwt : ((st.s.tasks.getD j default).wait == WaitAttestation) = true := by rw [hw]; rfl
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  simp only [hg]
  rw [hwt]
  generalize passAttested st j = p at hH hM hG ⊢
  obtain ⟨held, st1⟩ := p
  dsimp only at hH hM hG
  cases held
  · dsimp only
    simp only [Bool.false_eq_true, ↓reduceIte]
    refine Or.inr ⟨by trivial, ?_⟩
    have fin : ∀ X : Stepping, Grows st X →
        ∃ l, (emit X ({ (default : Effect) with
          kind := EffectEndStep, step := workedEnd w } : Effect)).2.effects = st.effects ++ l ∧
        ∃ f ∈ l, f.kind = EffectEndStep ∧ f.step = workedEnd w := by
      intro X ⟨m, hm⟩
      obtain ⟨l, hl, hf⟩ := emit_effect ⟨m, hm⟩ ({ (default : Effect) with
        kind := EffectEndStep, step := workedEnd w } : Effect)
      exact ⟨l, hl, _, hf, rfl, rfl⟩
    generalize st1.s.tasks.getD j default = T
    split
    · exact fin _ (hG.trans ((grows_mootOwed _ _ _).trans ((grows_forgetRunningAgent _ _).trans
        ((grows_with_tasks _ _).trans (grows_tellEnded _ _)))))
    · exact fin _ (hG.trans ((grows_mootOwed _ _ _).trans ((grows_with_tasks _ _).trans (grows_enter _ _ _ _ _ _))))
  · dsimp only
    simp only [↓reduceIte, Bool.not_true, Bool.false_eq_true]
    left
    obtain ⟨h1, h2⟩ := hH rfl hj
    exact ⟨by trivial, h1, hM rfl, h2⟩

theorem passRecorded_waiting (st : Stepping) (ti : Nat)
    (hw : (st.s.tasks.getD ti default).wait = WaitAttestation) :
    passRecorded st ti = (st.s.tasks.getD ti default, true) := by
  unfold passRecorded
  dsimp only
  have h1 : ((st.s.tasks.getD ti default).wait != WaitAttestation) = false := by rw [hw]; decide
  have h2 : ((st.s.tasks.getD ti default).wait != "") = true := by rw [hw]; decide
  simp only [h1, h2, Bool.and_false, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
  rfl

theorem gateRead_bool (st : Stepping) (t : Task) (ha : st.s.attests = true) :
    (st.s.attests && merges t && lastStepOf t && decide (t.«at» < Int64.ofNat t.line.length)) = true ↔ GateRead t := by
  unfold GateRead lastStepOf
  simp only [ha, Bool.true_and, Bool.and_eq_true, Bool.not_eq_true', decide_eq_true_eq]
  constructor
  · rintro ⟨⟨h1, h2, h3⟩, h4⟩; exact ⟨h1, h2, h3, h4⟩
  · rintro ⟨h1, h2, h3, h4⟩; exact ⟨⟨h1, h2, h3⟩, h4⟩

theorem put_self (x : Stepping) (j : Nat) :
    ({ x with s.tasks := putTask x.s.tasks j (x.s.tasks.getD j default) } : Stepping) = x := by
  simp only [putTask, set_getD_self]

/-- A pass of a task waiting for its attestation: held where the gate is read and shut; else its wait left, the task
otherwise as it was. -/
theorem passAttested_waiting (x : Stepping) (j : Nat) (hj : j < x.s.tasks.length) (ha : x.s.attests = true)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation)
    (hs : (x.s.tasks.getD j default).state ≠ TaskPassed) :
    ((passAttested x j).1 = true ↔ GateRead (x.s.tasks.getD j default) ∧ ¬ GateOpensAt x j) ∧
    ((passAttested x j).1 = false →
      (passAttested x j).2.s.tasks.getD j default = { x.s.tasks.getD j default with wait := "" }) := by
  rw [passAttested_eq, recordThen_eq, passRecorded_waiting x j hw]
  dsimp only
  rw [passGate_eq, put_self]
  have hM := (whole_mergeAttested x j).2 j
  have hMl : j < (mergeAttested x j).2.s.tasks.length := by rw [(whole_mergeAttested x j).1.length]; exact hj
  have hMj := hM.of_ne hs
  have hG := gate_iff x j
  split
  · rename_i hc
    have hR := (gateRead_bool x _ ha).mp hc
    split
    · rename_i ho
      have ho' : (mergeAttested x j).1 = false := by simpa using ho
      refine ⟨⟨fun _ => ⟨hR, fun h => ?_⟩, fun _ => rfl⟩, fun h => by simp at h⟩
      rw [hG.mpr h] at ho'
      exact Bool.noConfusion ho'
    · rename_i ho
      have ho' : (mergeAttested x j).1 = true := by simpa using ho
      have hw' : (((mergeAttested x j).2.s.tasks.getD j default).wait != "") = true := by rw [hMj, hw]; decide
      split
      · refine ⟨⟨fun h => by simp at h, fun h => absurd (hG.mp ho') h.2⟩, fun _ => ?_⟩
        show (putTask (mergeAttested x j).2.s.tasks j _).getD j default = _
        simp only [putTask]
        rw [getD_set_self hMl, hMj]
      · rename_i hw0
        exact absurd hw' hw0
  · rename_i hc
    split
    · refine ⟨⟨fun h => by simp at h, fun h => absurd ((gateRead_bool x _ ha).mpr h.1) hc⟩, fun _ => ?_⟩
      show (putTask x.s.tasks j _).getD j default = _
      simp only [putTask]
      rw [getD_set_self hj]
    · rename_i hch
      exact absurd rfl hch

/-- doc.go lines 551-561, a move on from the stepping `B` of the task at index `i`, its wait left, carrying `c`, telling
`ended`, its run `w` ended as `workedEnd` says (passed unless `w` names a result), on the plan of the settle's input
state `s`. The task first leaves its place (`Leaves`: each start still owed to it there mooted, no longer wanted;
LEGION's decision of 2026-12-19 04:37:14Z, #10082 design row 3). Past the last place the task is done, or passed where
`s` attests and its line holds no merge (doc.go 558-559, `doneState`); it leaves the running agents (`leftAgents`,
doc.go:114-118); `ended` is told and the run's end emitted, numbered one after another from the last effect id the
leaving leaves (doc.go:16-18); nothing else changes (`EntryOutput`). Else it stands at the next place, which is entered
(`Entry`) from the stepping the leaving leaves. -/
def MovesFrom (s : State) (B : Stepping) (i : Nat) (c : Handoff) (ended : Notice) (w : StepRecord) (s' : State)
    (effs : List Effect) : Prop :=
  let T := B.s.tasks.getD i default
  let L := Leaves B T.id T.«at»
  let tail := [endStepOf (workedEnd w)]
  (T.«at» + 1 > Int64.ofNat T.line.length →
    EntryOutput { L.s with tasks := B.s.tasks.set i { T with state := doneState s T } }
      (afterTold ended L.s.lastEffect) (leftAgents L.s T.id) (L.effects ++ toldAt ended (L.s.lastEffect + 1)) tail
      s' effs) ∧
  (¬ T.«at» + 1 > Int64.ofNat T.line.length →
    Entry L i { T with «at» := T.«at» + 1 } false c "" ended tail s' effs)

theorem movesFrom_congr {s : State} {B : Stepping} {k : Nat} {c : Handoff} {e : Notice} {w : StepRecord}
    {s1 s2 : State} {e1 e2 : List Effect} (h : MovesFrom s B k c e w s1 e1) (hs : s1 = s2) (he : e1 = e2) :
    MovesFrom s B k c e w s2 e2 :=
  hs ▸ he ▸ h

/-- A member's move only marks its take. Otherwise a move on the gate lets through is a `MovesFrom` of the
stepping the pass leaves, on a plan that attests as that stepping does. -/
theorem moveOn_moves (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord) {s : State}
    (hsB : (passAttested x j).2.s.attests = s.attests) (hj : j < x.s.tasks.length)
    (hN : (x.s.tasks.map (·.id)).Nodup) (h : (passAttested x j).1 = false) :
    if x.group.isSome then (moveOn x j c n w).s = x.s ∧ (moveOn x j c n w).effects = x.effects
    else MovesFrom s (passAttested x j).2 j c n w (moveOn x j c n w).s (moveOn x j c n w).effects := by
  cases hg : x.group
  case some g =>
    rw [moveOn_group x j c n w hg]
    simp only [hg, Option.isSome_some, ↓reduceIte, and_self]
  simp only [hg, Option.isSome_none, Bool.false_eq_true, ↓reduceIte]
  have hm := moveOn_through (c := c) (n := n) (w := w) h hg
  have hids : (passAttested x j).2.s.tasks.map (·.id) = x.s.tasks.map (·.id) := (passAttested_frame x j).1.1.2.2.1
  generalize (passAttested x j).2 = B at hm hids hsB
  rw [hm]
  have hlB : j < B.s.tasks.length := by rw [length_of_ids hids]; exact hj
  have hNB : (B.s.tasks.map (·.id)).Nodup := by rw [hids]; exact hN
  unfold MovesFrom
  dsimp only
  split
  · rename_i hd
    have hD : doneState B.s (B.s.tasks.getD j default) = doneState s (B.s.tasks.getD j default) := by
      unfold doneState
      rw [hsB]
    refine ⟨fun _ => ?_, fun h => absurd hd h⟩
    rw [hD, forgetRunningAgent_left]
    simp only [emit_eq, tellEnded_spec]
    exact ⟨rfl, rfl⟩
  · rename_i hd
    have hti : (taskIndex B.s.tasks ({ B.s.tasks.getD j default with
        «at» := (B.s.tasks.getD j default).«at» + 1 } : Task).id).1 = j := by
      show (taskIndex B.s.tasks (B.s.tasks.getD j default).id).1 = j
      rw [taskIndex_nodup hNB hlB]
    obtain ⟨-, -, -, he⟩ := enters (B := Leaves B (B.s.tasks.getD j default).id (B.s.tasks.getD j default).«at»)
      (i := j) (T' := { B.s.tasks.getD j default with «at» := (B.s.tasks.getD j default).«at» + 1 }) rfl hti hlB
      false c "" n
    simp only [Leaves_tasks] at he
    refine ⟨fun h => absurd h hd, fun _ => ?_⟩
    generalize enter { Leaves B (B.s.tasks.getD j default).id (B.s.tasks.getD j default).«at» with
      s.tasks := B.s.tasks.set j { B.s.tasks.getD j default with
      «at» := (B.s.tasks.getD j default).«at» + 1 } } { B.s.tasks.getD j default with
      «at» := (B.s.tasks.getD j default).«at» + 1 } false c "" n = E at he ⊢
    have hx := enters_extend [endStepOf (workedEnd w)] he
    rw [emit_eq]
    exact hx

/-! ## The rounds that make tasks done -/

theorem growAttested_told (s : State) (T : List Told) :
    ∀ (fuel : Nat) (r : List String), growAttested { s with told := T } fuel r = growAttested s fuel r
  | 0, _ => rfl
  | fuel + 1, r => by
    rw [growAttested, growAttested, show attestedPass { s with told := T } r = attestedPass s r from rfl]
    cases attestedPass s r with
    | none => rfl
    | some p =>
      obtain ⟨r', g⟩ := p
      dsimp only
      rw [growAttested_told s T fuel r']

theorem complete_told (s : State) (T : List Told) (t : Task) :
    AttestationComplete { s with told := T } t ↔ AttestationComplete s t := by
  unfold AttestationComplete
  have h1 : taskAttested { s with told := T } t.id = taskAttested s t.id := growAttested_told s T _ _
  rw [h1]
  exact Iff.rfl

theorem complete_upd (s : State) (ts : List Task) (T : List Told) (L : Core.EffectID) (t : Task) :
    AttestationComplete { s with tasks := ts, told := T, lastEffect := L } t ↔
      AttestationComplete { s with tasks := ts } t := by
  unfold AttestationComplete
  have h1 : taskAttested { s with tasks := ts, told := T, lastEffect := L } t.id =
      taskAttested { s with tasks := ts } t.id := by
    unfold taskAttested
    rw [show ({ s with tasks := ts, told := T, lastEffect := L } : State) =
      { ({ { s with tasks := ts } with told := T } : State) with lastEffect := L } from rfl,
      growAttested_lastEffect, growAttested_told]
  rw [h1]
  exact Iff.rfl

theorem finished_rest {s a : State} (h : Rest s a) : finished a = finished { s with tasks := a.tasks } := by
  obtain ⟨T, L, ha⟩ := h
  generalize a.tasks = ts at ha ⊢
  subst ha
  funext t
  have hc := complete_upd s ts T L t
  unfold finished
  by_cases hp : t.state = TaskPassed ∧ AttestationComplete { s with tasks := ts } t
  · rw [ite_eq_left ⟨hp.1, hc.mpr hp.2⟩, ite_eq_left hp]
  · rw [ite_eq_right (fun h => hp ⟨h.1, hc.mp h.2⟩), ite_eq_right hp]

theorem Keeps3.refl (a : State) : Keeps3 a a := rfl

theorem Keeps3.trans {a b c : State} (h1 : Keeps3 a b) (h2 : Keeps3 b c) : Keeps3 a c := by
  unfold Keeps3 at *
  generalize c.tasks = ts at h2 ⊢
  generalize c.told = T at h2 ⊢
  generalize c.lastEffect = L at h2 ⊢
  subst h2
  rw [h1]

theorem Keeps3.rest {s a : State} (h : Keeps3 s a) : Rest s a := ⟨_, _, h⟩

theorem keeps3_tellInputHead (st : Stepping) (input source verdict head : String) :
    Keeps3 st.s (tellInputHead st input source verdict head).s := by
  unfold tellInputHead
  simp only [Id.run_pure, Id.run_bind]
  refine forIn_invariant _ st _ (fun x => Keeps3 st.s x.s) (Keeps3.refl _) ?_
  intro _ x hx
  repeat' split
  all_goals first
    | exact hx
    | exact hx.trans rfl
    | (simp only [ForInStep.run, emit]; exact hx.trans rfl)

theorem keeps3_queue (x : Stepping) (s : State) (T : Task) : Keeps3 x.s (queueAttestationRead x s T).s := by
  rcases queue_state x s T with h | h <;> rw [h]
  · exact Keeps3.refl _
  · rfl

theorem keeps3_finishPass (X : Stepping) : Keeps3 X.s (finishPass X).s := by
  unfold finishPass
  refine forIn_pos (P := fun _ (p : Stepping × Nat) => Keeps3 X.s p.1.s) _ _ _ ?_ ?_
  · refine forIn_invariant _ X _ (fun y => Keeps3 X.s y.s) (Keeps3.refl _) ?_
    intro _ y hy
    dsimp only
    split
    · exact hy
    · refine forIn_invariant _ y _ (fun z => Keeps3 X.s z.s) hy ?_
      intro _ z hz
      split
      · exact hz.trans (keeps3_tellInputHead _ _ _ _ _)
      · exact hz
  · rintro n hn ⟨y, i⟩ hy
    dsimp only at hy ⊢
    split
    · exact ⟨_, rfl, hy⟩
    · split
      · exact ⟨_, rfl, hy.trans (keeps3_queue _ _ _)⟩
      · exact ⟨_, rfl, (hy.trans (keeps3_queue _ _ _)).trans rfl⟩

theorem doneTasks_eq (ts : List Task) : doneTasks ts = doneCount ts := by
  unfold doneTasks doneCount
  simp only [Id.run_pure, Id.run_bind]
  suffices ∀ n, (forIn ts n fun t r => if (t.state == TaskDone) = true then pure (ForInStep.yield (r + 1))
      else pure (ForInStep.yield r) : Id Nat) = n + (ts.filter fun t => t.state == TaskDone).length by
    exact (this 0).trans (Nat.zero_add _)
  induction ts with
  | nil => intro n; rfl
  | cons t ts ih =>
    intro n
    rw [List.forIn_cons, List.filter_cons]
    by_cases h : (t.state == TaskDone) = true
    · simp only [h, ↓reduceIte, List.length_cons]
      show (forIn ts (n + 1) _ : Id Nat) = _
      rw [ih, Nat.add_assoc, Nat.add_comm 1]
    · simp only [h, Bool.false_eq_true, ↓reduceIte]
      exact ih n

theorem finishRounds_tasks (s : State) :
    ∀ (fuel : Nat) (X : Stepping), Keeps3 s X.s → (finishRounds fuel X).s.tasks = roundsOf s fuel X.s.tasks
  | 0, _, _ => rfl
  | fuel + 1, X, h => by
    have hY : (finishPass X).s.tasks = roundOf s X.s.tasks := by
      rw [(finishPass_tasks X).1, finished_rest h.rest]
      rfl
    have hK : Keeps3 s (finishPass X).s := h.trans (keeps3_finishPass X)
    unfold finishRounds
    dsimp only
    rw [roundsOf, ← hY, doneTasks_eq, doneTasks_eq]
    by_cases hc : doneCount (finishPass X).s.tasks = doneCount X.s.tasks
    · simp only [hc, beq_self_eq_true, ↓reduceIte]
    · have hc' : (doneCount (finishPass X).s.tasks == doneCount X.s.tasks) = false := by simpa using hc
      simp only [hc', hc, Bool.false_eq_true, ↓reduceIte]
      exact finishRounds_tasks s fuel _ hK

/-- The copy's finish makes done exactly the tasks the rounds of doc.go lines 651-652 make done. -/
theorem finishAttested_tasks (st : Stepping) : (finishAttested st).s.tasks = finishedTasks st.s :=
  finishRounds_tasks st.s _ st (Keeps3.refl _)

/-- The copy's rounds are the rounds `roundsWritten` repeats, fuel for fuel: the same stop test, each round whole. -/
theorem finishRounds_eq : ∀ (fuel : Nat) (X : Stepping), finishRounds fuel X = roundsWritten fuel X
  | 0, _ => rfl
  | fuel + 1, X => by
    unfold finishRounds roundsWritten
    dsimp only
    rw [finishPass_eq, doneTasks_eq, doneTasks_eq]
    have ht : (roundWritten X).s.tasks = roundOf X.s X.s.tasks := rfl
    rw [ht]
    by_cases hc : doneCount (roundOf X.s X.s.tasks) = doneCount X.s.tasks
    · simp only [hc, beq_self_eq_true, ↓reduceIte]
    · have hc' : (doneCount (roundOf X.s X.s.tasks) == doneCount X.s.tasks) = false := by simpa using hc
      simp only [hc', hc, Bool.false_eq_true, ↓reduceIte]
      exact finishRounds_eq fuel _

/-- doc.go:651-652 and 662-663: the copy's finish is the rounds whole (`RoundsWrite`). -/
theorem finishAttested_eq (X : Stepping) : finishAttested X = roundsWritten (X.s.tasks.length + 1) X :=
  finishRounds_eq _ X

theorem roundsOf_keeps {s a : State} (h : Keeps3 s a) : ∀ (n : Nat) (ts : List Task), roundsOf a n ts = roundsOf s n ts
  | 0, _ => rfl
  | n + 1, ts => by
    have hr : roundOf a ts = roundOf s ts := by
      unfold roundOf
      have hk : Rest s { a with tasks := ts } := ⟨a.told, a.lastEffect, by unfold Keeps3 at h; conv => lhs; rw [h]⟩
      rw [finished_rest hk]
    simp only [roundsOf, hr, roundsOf_keeps h n]

/-! ## What the rounds and the reads write -/

theorem Keeps4.trans {a b c : State} (h1 : Keeps4 a b) (h2 : Keeps4 b c) : Keeps4 a c := by
  unfold Keeps4 at *
  generalize c.tasks = ts at h2 ⊢
  generalize c.told = T at h2 ⊢
  generalize c.lastEffect = L at h2 ⊢
  generalize c.runningAgents = ra at h2 ⊢
  subst h2
  rw [h1]

theorem Keeps3.keeps4 {a b : State} (h : Keeps3 a b) : Keeps4 a b := by
  unfold Keeps3 Keeps4 at *
  rw [h]

theorem RoundsFrame.refl (X : Stepping) : RoundsFrame X X :=
  ⟨by unfold Keeps4; rfl, rfl, fun _ h => h, [], by simp, by simp, by simp⟩

theorem keeps4_issue {a b : State} (h : Keeps4 a b) : b.issue = a.issue := by rw [h]

theorem RoundsFrame.trans {X Y Z : Stepping} (h1 : RoundsFrame X Y) (h2 : RoundsFrame Y Z) : RoundsFrame X Z := by
  obtain ⟨s1, a1, t1, l1, e1, n1, f1⟩ := h1
  obtain ⟨s2, a2, t2, l2, e2, n2, f2⟩ := h2
  refine ⟨s1.trans s2, a2.trans a1, fun T h => t2 T (t1 T h), l1 ++ l2, by rw [e2, e1, List.append_assoc], ?_, ?_⟩
  · rw [n2, n1, List.length_append, Int64.ofNat_add, Int64.add_assoc]
  · intro f hf
    rcases List.mem_append.mp hf with hf | hf
    · rcases f1 f hf with h | ⟨hk, hw, T, hT, hT1, hT2⟩
      · exact Or.inl h
      · exact Or.inr ⟨hk, hw, T, t2 T hT, hT1, hT2⟩
    · rcases f2 f hf with h | ⟨hk, ⟨i, so, hd, hw⟩, T, hT, hT1, hT2⟩
      · exact Or.inl h
      · exact Or.inr ⟨hk, ⟨i, so, hd, by rw [hw, keeps4_issue s1]⟩, T, hT, hT1, fun h => hT2 (t1 T h)⟩

theorem roundsFrame_emit_read (x : Stepping) (e : Effect) (hk : e.kind = EffectReadInputs) :
    RoundsFrame x (emit x e).2 :=
  ⟨by unfold Keeps4; rfl, rfl, fun _ h => h, [{ e with id := x.s.lastEffect + 1 }], rfl, by simp [emit],
    fun f hf => by simp only [List.mem_singleton] at hf; subst hf; exact Or.inl hk⟩

theorem roundsFrame_tasks (x : Stepping) (ts : List Task) : RoundsFrame x { x with s.tasks := ts } :=
  ⟨by unfold Keeps4; rfl, rfl, fun _ h => h, [], by simp, by simp, by simp⟩

theorem roundsFrame_queue (x : Stepping) (s : State) (T : Task) : RoundsFrame x (queueAttestationRead x s T) := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals first | exact RoundsFrame.refl _ | exact roundsFrame_emit_read _ _ rfl

theorem toldOrder_eq {x y : Told} (h : ((compare x.kind y.kind).then (compare x.key y.key)) = .eq) : x = y := by
  simp only [Ordering.then_eq_eq] at h
  cases x
  cases y
  simp only [Told.mk.injEq]
  exact ⟨Std.LawfulEqOrd.eq_of_compare h.1, Std.LawfulEqOrd.eq_of_compare h.2⟩

theorem mem_putTold_of_mem {l : List Told} {v x : Told} (hx : x ∈ l) : x ∈ putTold l v := by
  by_cases h : ((compare x.kind v.kind).then (compare x.key v.key)) = .eq
  · rw [toldOrder_eq h]
    exact mem_put_self _ _ _
  · exact mem_put_of_mem hx h

/-- One told message of an input's head, then its tell: what `tellInputHead` adds for one task. -/
theorem roundsFrame_tell_emit {x p : Stepping} (hp : RoundsFrame x p) (told : Told) (hk : told.kind = ToldInputHead)
    (hc : told ∉ p.s.told) (e : Effect) (hek : e.kind = EffectTell)
    (hw : ∃ input source head, e.tell.why = inputHeadWords input p.s.issue "passed" head source e.tell.task) :
    RoundsFrame x (emit { p with s.told := putTold p.s.told told } e).2 := by
  obtain ⟨s1, a1, t1, l1, e1, n1, f1⟩ := hp
  refine ⟨s1.trans (by unfold Keeps4; rfl), a1, fun T h => mem_putTold_of_mem (t1 T h),
    l1 ++ [{ e with id := p.s.lastEffect + 1 }], by simp only [emit, e1, List.append_assoc], ?_, ?_⟩
  · simp only [emit, n1, List.length_append, List.length_singleton, Int64.ofNat_add, Int64.add_assoc]
    rfl
  · intro f hf
    rcases List.mem_append.mp hf with hf | hf
    · rcases f1 f hf with h | ⟨hk', hw', T, hT, hT1, hT2⟩
      · exact Or.inl h
      · exact Or.inr ⟨hk', hw', T, mem_putTold_of_mem hT, hT1, hT2⟩
    · simp only [List.mem_singleton] at hf
      subst hf
      obtain ⟨i, so, hd, hw⟩ := hw
      have hiss : p.s.issue = x.s.issue := keeps4_issue s1
      refine Or.inr ⟨hek, ⟨i, so, hd, ?_⟩, told, ?_, hk, fun h => hc (t1 _ h)⟩
      · show e.tell.why = _
        rw [hw, hiss]
      · show told ∈ putTold p.s.told told
        exact mem_put_self _ _ _

theorem not_mem_of_contains {l : List Told} {a : Told} (h : l.contains a = false) : a ∉ l := fun hm => by
  have h2 := List.elem_eq_true_of_mem hm
  unfold List.contains at h
  rw [h] at h2
  exact Bool.noConfusion h2

theorem roundsFrame_tellInputHead (x : Stepping) (input source head : String) :
    RoundsFrame x (tellInputHead x input source "passed" head) := by
  unfold tellInputHead
  simp only [Id.run_pure, Id.run_bind]
  refine forIn_invariant _ x _ (fun p => RoundsFrame x p) (RoundsFrame.refl _) ?_
  intro id p hp
  repeat' split
  all_goals first
    | exact hp
    | (rename_i hc
       exact roundsFrame_tell_emit hp _ rfl (not_mem_of_contains (Bool.eq_false_iff.mpr hc)) _ rfl ⟨_, _, _, rfl⟩)

theorem roundsFrame_finishPass (X : Stepping) : RoundsFrame X (finishPass X) := by
  unfold finishPass
  refine forIn_pos (P := fun _ (p : Stepping × Nat) => RoundsFrame X p.1) _ _ _ ?_ ?_
  · refine forIn_invariant _ X _ (fun y => RoundsFrame X y) (RoundsFrame.refl _) ?_
    intro _ y hy
    dsimp only
    split
    · exact hy
    · refine forIn_invariant _ y _ (fun z => RoundsFrame X z) hy ?_
      intro _ z hz
      split
      · exact hz.trans (roundsFrame_tellInputHead _ _ _ _)
      · exact hz
  · rintro n hn ⟨y, i⟩ hy
    dsimp only at hy ⊢
    split
    · exact ⟨_, rfl, hy⟩
    · split
      · exact ⟨_, rfl, hy.trans (roundsFrame_queue _ _ _)⟩
      · exact ⟨_, rfl, (hy.trans (roundsFrame_queue _ _ _)).trans (roundsFrame_tasks _ _)⟩

theorem roundsFrame_finishAttested (X : Stepping) : RoundsFrame X (finishAttested X) :=
  finishRounds_inv (fun y => RoundsFrame X y) (fun y hy => hy.trans (roundsFrame_finishPass y)) _ _
    (RoundsFrame.refl _)

/-- The rounds keep the runs: the settle's first-join clause reads them as the settle began. -/
theorem finishAttested_runs (st : Stepping) : (finishAttested st).s.runs = st.s.runs := by
  have h := (roundsFrame_finishAttested st).1
  unfold Keeps4 at h
  rw [h]

/-- The rounds whole write within their frame. -/
theorem roundsFrame_of_write {X Y : Stepping} (h : RoundsWrite X Y) : RoundsFrame X Y := by
  unfold RoundsWrite at h
  rw [h, ← finishAttested_eq]
  exact roundsFrame_finishAttested X

/-- The copy's finish writes the rounds whole. -/
theorem roundsWrite_finishAttested (X : Stepping) : RoundsWrite X (finishAttested X) := finishAttested_eq X

theorem roundsFrame_mergeAttested (x : Stepping) (j : Nat) :
    RoundsFrame x (mergeAttested x j).2 ∧ (mergeAttested x j).2.s.tasks = finishedTasks x.s := by
  have hF : RoundsFrame x (finishAttested x) ∧ (finishAttested x).s.tasks = finishedTasks x.s :=
    ⟨roundsFrame_finishAttested x, finishAttested_tasks x⟩
  rw [mergeAttested_reads]
  dsimp only
  split
  · exact hF
  refine ⟨hF.1.trans (roundsFrame_queue _ _ _), ?_⟩
  show (queueAttestationRead (finishAttested x) (finishAttested x).s
    ((finishAttested x).s.tasks.getD j default)).s.tasks = _
  rcases queue_state (finishAttested x) (finishAttested x).s ((finishAttested x).s.tasks.getD j default) with h | h
  · rw [h]
    exact hF.2
  · rw [h]
    exact hF.2

/-- The tasks the attestation wait leaves: the task at `j` waiting. It also withdraws the starts still owed at its place
(`waitAttestation_withdraws`), so it is not a frame of the rounds. -/
theorem waitAttestation_setTasks (M : Stepping) (j : Nat) :
    (waitAttestation M j).s.tasks = M.s.tasks.set j { M.s.tasks.getD j default with wait := WaitAttestation } := by
  obtain ⟨-, -, -, -, ht, -⟩ := waitAttestation_withdraws M j
  exact ht

theorem waitAttestation_attests (M : Stepping) (j : Nat) : (waitAttestation M j).s.attests = M.s.attests := by
  obtain ⟨-, -, -, ⟨tasks, ra, L, O, hs⟩, -, -⟩ := waitAttestation_withdraws M j
  rw [hs]

/-- doc.go:569-574, the copy's gate read is `gateRead`: the rounds whole, then the ancestry read, whatever the other
tasks (`mergeAttested_reads`). -/
theorem mergeAttested_gateRead (x : Stepping) (j : Nat) : (mergeAttested x j).2 = gateRead x j := by
  rw [mergeAttested_reads, finishAttested_eq]
  rfl

theorem passAttested_held_eq (x : Stepping) (j : Nat) (hw : (x.s.tasks.getD j default).wait = WaitAttestation)
    (hb : (passAttested x j).1 = true) : (passAttested x j).2 = waitAttestation (mergeAttested x j).2 j := by
  revert hb
  rw [passAttested_eq, recordThen_eq, passRecorded_waiting x j hw]
  dsimp only
  rw [passGate_eq, put_self]
  generalize mergeAttested x j = M
  split
  · split
    · intro _
      rfl
    · split <;> intro h <;> simp at h
  · split <;> intro h <;> simp at h

/-- The copy's held pass of a task that waits for attestation is the `HeldMove`. -/
theorem held_writes (x : Stepping) (j : Nat) (hw : (x.s.tasks.getD j default).wait = WaitAttestation)
    (hb : (passAttested x j).1 = true) : HeldMove x j (passAttested x j).2 := by
  rw [passAttested_held_eq x j hw hb, mergeAttested_gateRead]
  rfl

/-- The copy's pass of a task that waits for attestation, on an attesting plan, where the gate lets it through, is
`passedFrom`. -/
theorem passAttested_passedFrom (x : Stepping) (j : Nat) (ha : x.s.attests = true)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation) (hb : (passAttested x j).1 = false) :
    (passAttested x j).2 = passedFrom x j := by
  revert hb
  rw [passAttested_eq, recordThen_eq, passRecorded_waiting x j hw]
  dsimp only
  rw [passGate_eq, put_self, mergeAttested_gateRead]
  unfold passedFrom
  split
  · rename_i hc
    rw [ite_eq_left ((gateRead_bool x _ ha).mp hc)]
    split
    · intro h
      simp at h
    · split
      · intro _
        rfl
      · rename_i hw0
        intro _
        have h0 : ((gateRead x j).s.tasks.getD j default).wait = "" := by simpa using hw0
        have hT : ({ (gateRead x j).s.tasks.getD j default with wait := "" } : Task) =
            (gateRead x j).s.tasks.getD j default := by
          rw [← h0]
        dsimp only
        rw [hT, set_getD_self]
  · rename_i hc
    rw [ite_eq_right (fun h => hc ((gateRead_bool x _ ha).mpr h))]
    simp only [↓reduceIte]
    intro _
    rfl

/-- The gate read writes within the rounds' frame, and leaves the tasks the rounds leave: it is the copy's gate read
(`mergeAttested_gateRead`), the rounds then at most one ancestry read. -/
theorem roundsFrame_gateRead (X : Stepping) (k : Nat) :
    RoundsFrame X (gateRead X k) ∧ (gateRead X k).s.tasks = finishedTasks X.s := by
  rw [← mergeAttested_gateRead]
  exact roundsFrame_mergeAttested X k

theorem keeps4_attests {a b : State} (h : Keeps4 a b) : b.attests = a.attests := by rw [h]

/-- The pass recorded keeps the time. -/
theorem passedFrom_at (X : Stepping) (k : Nat) : (passedFrom X k).«at» = X.«at» := by
  unfold passedFrom
  dsimp only
  split
  · exact (roundsFrame_gateRead X k).1.2.1
  · rfl

/-- The pass recorded keeps whether the plan attests. -/
theorem passedFrom_attests (X : Stepping) (k : Nat) : (passedFrom X k).s.attests = X.s.attests := by
  unfold passedFrom
  dsimp only
  split
  · exact keeps4_attests (roundsFrame_gateRead X k).1.1
  · rfl

/-- A move on the gate lets through keeps the time of the pass it starts from. -/
theorem moveOn_at_through {x : Stepping} {j : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : (passAttested x j).1 = false) (hg : x.group = none) :
    (moveOn x j c n w).«at» = (passAttested x j).2.«at» := by
  rw [moveOn_through h hg]
  dsimp only
  split
  · simp only [emit_eq, tellEnded_spec, forgetRunningAgent_left]
    rfl
  · simp only [emit_eq]
    exact enter_at _ _ _ _ _ _

/-- The gate read on a stepping `X` that is the input `st` but for its tasks, told messages and effect ids: the rounds
on `X`'s tasks, the rest `st`'s. -/
theorem gateOpensAt_iff {st X : Stepping} (h : Keeps3 st.s X.s) (k : Nat) :
    GateOpensAt X k ↔
      GateOpen { st.s with tasks := roundsOf st.s (X.s.tasks.length + 1) X.s.tasks }
        ((roundsOf st.s (X.s.tasks.length + 1) X.s.tasks).getD k default) := by
  have hT : (finishAttested X).s.tasks = roundsOf st.s (X.s.tasks.length + 1) X.s.tasks := by
    rw [show finishAttested X = finishRounds (X.s.tasks.length + 1) X from rfl,
      finishRounds_tasks X.s _ X (Keeps3.refl _), roundsOf_keeps h]
  have hK : Keeps3 st.s (finishAttested X).s :=
    h.trans (finishRounds_inv (fun y => Keeps3 X.s y.s) (fun y hy => hy.trans (keeps3_finishPass y)) _ _
      (Keeps3.refl _))
  unfold GateOpensAt GateOpen
  generalize (finishAttested X).s = F at hT hK ⊢
  generalize roundsOf st.s (X.s.tasks.length + 1) X.s.tasks = R at hT ⊢
  have hc : ∀ t, AttestationComplete F t ↔ AttestationComplete { st.s with tasks := R } t := fun t => by
    unfold Keeps3 at hK
    rw [hK, hT]
    exact complete_upd st.s R F.told F.lastEffect t
  rw [hT]
  exact ⟨fun ⟨h1, h2⟩ => ⟨h1, h2.imp id (hc _).mp⟩, fun ⟨h1, h2⟩ => ⟨h1, h2.imp id (hc _).mpr⟩⟩

/-! ## The stepping at a task's move -/

theorem settlePass_eq (st : Stepping) :
    settlePass st = if (!st.s.attests || st.s.lingers) = true then st
      else Id.run (forIn (finishAttested st).s.tasks (finishAttested st) (settleBody (finishAttested st).s)) := by
  unfold settlePass
  rfl

theorem settleBody_yield (settled : State) (t : Task) (st : Stepping) :
    settleBody settled t st = ForInStep.yield (settleStep settled t st) := by
  have : ∃ y, settleBody settled t st = ForInStep.yield y := by
    unfold settleBody
    dsimp only [Id.run, pure, bind]
    repeat' split
    all_goals exact ⟨_, rfl⟩
  obtain ⟨y, hy⟩ := this
  unfold settleStep
  rw [hy]

theorem settleAt_succ (st : Stepping) {j : Nat} (hj : j < (finishAttested st).s.tasks.length) :
    settleAt st (j + 1) =
      settleStep (finishAttested st).s ((finishAttested st).s.tasks.getD j default) (settleAt st j) := by
  unfold settleAt
  rw [List.take_add_one, List.foldl_append]
  simp [List.getElem?_eq_getElem hj, List.getD_eq_getElem?_getD]

theorem rejoin_attests (st : Stepping) (j : Nat) {c : Bool} : (rejoinAttester st j c).s.attests = st.s.attests := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  split
  · rcases waitVerifying_cases st j with h | ⟨-, h⟩ <;> rw [h] <;> rfl
  · simp only [emit, mootOwed_eq, clearRejoinedRound_eq]

theorem finishAttested_attests (st : Stepping) : (finishAttested st).s.attests = st.s.attests := by
  refine finishRounds_inv (fun x => x.s.attests = st.s.attests) ?_ _ _ rfl
  intro x hx
  rw [← hx]
  unfold finishPass
  refine (forIn_pos (P := fun _ (p : Stepping × Nat) => p.1.s.attests = x.s.attests) _ _ _ ?_ ?_)
  · refine forIn_invariant _ x _ (fun y => y.s.attests = x.s.attests) rfl ?_
    intro _ y hy
    dsimp only
    split
    · exact hy
    · refine forIn_invariant _ y _ (fun z => z.s.attests = x.s.attests) hy ?_
      intro _ z hz
      split
      · show (tellInputHead z _ _ _ _).s.attests = _
        rw [← hz]
        unfold tellInputHead
        simp only [Id.run_pure, Id.run_bind]
        refine forIn_invariant _ z _ (fun q => q.s.attests = z.s.attests) rfl ?_
        intro _ q hq
        repeat' split
        all_goals first | exact hq | (simp only [ForInStep.run, emit]; exact hq)
      · exact hz
  · rintro n hn ⟨y, i⟩ hy
    dsimp only at hy ⊢
    have hq : ∀ (q : Stepping) (s : State) (T : Task), (queueAttestationRead q s T).s.attests = q.s.attests :=
      fun q s T => by rcases queue_state q s T with h | h <;> rw [h]
    split
    · exact ⟨_, rfl, hy⟩
    · split
      · exact ⟨_, rfl, (hq _ _ _).trans hy⟩
      · exact ⟨_, rfl, (hq _ _ _).trans hy⟩

theorem mergeAttested_attests (st : Stepping) (ti : Nat) : (mergeAttested st ti).2.s.attests = st.s.attests := by
  rw [mergeAttested_reads]
  dsimp only
  split
  · exact finishAttested_attests st
  show (queueAttestationRead (finishAttested st) (finishAttested st).s
    ((finishAttested st).s.tasks.getD ti default)).s.attests = st.s.attests
  rcases queue_state (finishAttested st) (finishAttested st).s ((finishAttested st).s.tasks.getD ti default)
    with h | h <;> rw [h] <;> exact finishAttested_attests st

theorem passAttested_attests (st : Stepping) (j : Nat) : (passAttested st j).2.s.attests = st.s.attests := by
  rw [passAttested_eq, recordThen_eq, passGate_eq]
  have hR := mergeAttested_attests { st with s.tasks := putTask st.s.tasks j (passRecorded st j).1 } j
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j (passRecorded st j).1 } j = R at hR ⊢
  split
  · split
    · exact (waitAttestation_attests _ _).trans hR
    · split <;> exact hR
  · split <;> rfl

theorem moveOn_attests (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord) :
    (moveOn st j c n w).s.attests = st.s.attests := by
  cases hg : st.group
  case some g =>
    rw [moveOn_group st j c n w hg]
  have hP := passAttested_attests st j
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  simp only [hg]
  generalize passAttested st j = p at hP ⊢
  obtain ⟨held, st1⟩ := p
  dsimp only at hP ⊢
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    split
    · simp only [emit, tellEnded_attests, forgetRunningAgent_attests]; rw [mootOwed_eq]; exact hP
    · simp only [emit, enter_attests]; rw [mootOwed_eq]; exact hP
  · simp only [↓reduceIte]
    split
    · simp only [emit]; exact hP
    · exact hP

theorem settleBody_attests (settled : State) (t : Task) (x : Stepping) :
    ∀ y, settleBody settled t x = ForInStep.yield y → y.s.attests = x.s.attests := by
  intro y hy
  unfold settleBody at hy
  dsimp only [Id.run, pure, bind] at hy
  repeat' split at hy
  all_goals (injection hy with hy; subst hy)
  all_goals first
    | rfl
    | exact rejoin_attests _ _
    | exact moveOn_attests _ _ _ _ _
    | (rw [acceptedMove_s]; exact moveOn_attests _ _ _ _ _)

theorem settleStep_attests (settled : State) (t : Task) (x : Stepping) :
    (settleStep settled t x).s.attests = x.s.attests :=
  settleBody_attests settled t x _ (settleBody_yield settled t x)

theorem settleAt_attests (st : Stepping) (j : Nat) : (settleAt st j).s.attests = st.s.attests := by
  unfold settleAt
  suffices ∀ (l : List Task) (x : Stepping), x.s.attests = st.s.attests →
      (l.foldl (fun x t => settleStep (finishAttested st).s t x) x).s.attests = st.s.attests from
    this _ _ (finishAttested_attests st)
  intro l
  induction l with
  | nil => intro x h; exact h
  | cons t l ih => intro x h; exact ih _ ((settleStep_attests _ _ _).trans h)

/-! The serial settle never installs a member's take. -/

private theorem tellInputHead_group (st : Stepping) (id source verdict head : String) :
    (tellInputHead st id source verdict head).group = st.group := by
  unfold tellInputHead
  show (Id.run (forIn (m := Id) _ st _)).group = _
  apply C5Reach.forIn_keep (fun q : Stepping => q.group = st.group) rfl
  intro _ _ q hq
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals exact hq

private theorem queueRead_group (st : Stepping) (s : State) (T : Task) :
    (queueAttestationRead st s T).group = st.group := by
  unfold queueAttestationRead
  dsimp only
  split
  · rfl
  · split
    · rfl
    · split <;> rfl

private theorem fold_group {α : Type} (f : Stepping → α → Stepping)
    (h : ∀ q x, (f q x).group = q.group) (xs : List α) (q : Stepping) :
    (xs.foldl f q).group = q.group := by
  induction xs generalizing q with
  | nil => rfl
  | cons x xs ih => exact (ih (f q x)).trans (h q x)

private theorem roundWritten_group (st : Stepping) : (roundWritten st).group = st.group := by
  have hTells : (roundTells st).group = st.group := by
    unfold roundTells
    refine fold_group _ (fun q t => ?_) _ _
    split
    · rfl
    · refine fold_group _ (fun r a => ?_) _ _
      split
      · exact tellInputHead_group _ _ _ _ _
      · rfl
  unfold roundWritten roundReads
  exact (fold_group _ (fun q t => by split <;> first | rfl | exact queueRead_group _ _ _) _ _).trans hTells

private theorem roundsWritten_group : ∀ (fuel : Nat) (st : Stepping), (roundsWritten fuel st).group = st.group
  | 0, _ => rfl
  | fuel + 1, st => by
    unfold roundsWritten
    split
    · exact roundWritten_group st
    · exact (roundsWritten_group fuel (roundWritten st)).trans (roundWritten_group st)

theorem finishAttested_group (st : Stepping) : (finishAttested st).group = st.group := by
  rw [finishAttested_eq, roundsWritten_group]

/-- info: 'Workflow.SettleAttest.finishAttested_group' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms finishAttested_group

private theorem waitAttestation_group (st : Stepping) (j : Nat) :
    (waitAttestation st j).group = st.group := by
  rw [waitAttestation_eq]
  split
  · simp only [forgetRunningAgent_left, mootOwed_eq]
  · rfl

private theorem passAttested_group (st : Stepping) (j : Nat) : (passAttested st j).2.group = st.group := by
  have hR : ∀ q, (mergeAttested q j).2.group = q.group := by
    intro q
    rw [mergeAttested_reads]
    dsimp only
    split
    · exact finishAttested_group q
    · rw [queueRead_group, finishAttested_group]
  rw [passAttested_eq, recordThen_eq]
  generalize passRecorded st j = rec
  obtain ⟨t, ch⟩ := rec
  rw [passGate_eq]
  generalize he : mergeAttested { st with s.tasks := putTask st.s.tasks j t } j = R
  have hg : R.2.group = st.group := by rw [← he, hR]
  split
  · split
    · exact (waitAttestation_group R.2 j).trans hg
    · split <;> exact hg
  · split <;> rfl

private theorem holdsStart_group (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (r : String) (n : Notice) :
    (holdsStart st t mb c r n).2.group = st.group := by
  rcases hr : (retroHoldOf st.s t).2 with _ | _
  · rcases hc : childrenHold st t n.phase with _ | _
    · rw [holdsStart_none rfl hr hc]
      split <;> rfl
    · rw [holdsStart_children rfl hr hc]
      obtain ⟨cs, h⟩ := awaitChildren_eq st (taskIndex st.s.tasks t.id).1 t mb c r n
      rw [h]
  · rw [holdsStart_retro rfl hr, holdRetro_eq]
    dsimp only
    split <;> simp only [emit_eq, tellEnded_spec]

private theorem enterMembers_group (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), (enterMembers st t mb c reason ps told).group = st.group
  | [], _, _ => rfl
  | p :: ps, st, told => by
    simp only [enterMembers]
    rw [enterMembers_group t mb c reason ps _ default, Rows.enterMember_group]

private theorem enter_group (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    (enter st t mb c reason n).group = st.group := by
  have hRest : ∀ q U, (enterRest q U mb c reason n).group = q.group := by
    intro q U
    by_cases hg : (grouped U && isStepPlace U U.«at») = true
    · rw [enterRest_group _ _ _ _ _ _ hg]
      unfold enterGroup
      dsimp only
      rw [enterMembers_group]
      let U' : Task := { U with groupTaken := [], groupReturnTo := 0 }
      let Q := endGroupEntryRuns q U ((groupOf U).getLastD U.«at»)
      let q' : Stepping := { Q with s.tasks := putTask Q.s.tasks (taskIndex Q.s.tasks U.id).1 U' }
      change (mootAgentTask q' U.id Core.EntrySuperseded).group = q.group
      obtain ⟨ws, L, m, h⟩ := mootAgentTask_eq q' U.id Core.EntrySuperseded
      rw [h]
      change Q.group = q.group
      have hQ := congrArg Stepping.group (Rows.endGroupEntryRuns_frame q U ((groupOf U).getLastD U.«at»)).stepping
      exact hQ
    · have hg' := Bool.eq_false_iff.mpr hg
      by_cases ha : ((stepAt U U.«at»).1.phase == Accepting) = true
      · rw [enterRest_accepting _ _ _ _ _ _ ha hg', tellEnded_spec]
      · have ha' := Bool.eq_false_iff.mpr ha
        cases hb : agentBusy q.s U (stepAt U U.«at»).1 (claimOf q.s U U.«at»)
        · rw [enterRest_ready _ _ _ _ _ _ ha' hb hg', Rows.enterReady_group]
        · rw [enterRest_busy _ _ _ _ _ _ ha' hb hg', tellEnded_spec, waitAgent_eq]
  rw [enter_eq]
  dsimp only
  have hC : (clearSignOff (forgetRunningAgent st t.id) t).group = st.group := by
    obtain ⟨ra, rows, h⟩ := clearSignOff_forget_eq st t
    rw [h]
  split
  · obtain ⟨ra, h⟩ := rememberHeldRetroAgent_eq
      (holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason n).2 t.id
    rw [h, holdsStart_group, hC]
  · rw [hRest, holdsStart_group, hC]

theorem moveOn_no_take (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hg : st.group = none) : (moveOn st j c n w).group = none := by
  have hp := passAttested_group st j
  cases hh : (passAttested st j).1
  · rw [moveOn_through hh hg]
    dsimp only
    split
    · simpa only [emit_eq, tellEnded_spec, forgetRunningAgent_left, Leaves] using hp.trans hg
    · simpa only [emit_eq, enter_group, Leaves] using hp.trans hg
  · rw [moveOn_held hh hg]
    split
    · exact hp.trans hg
    · exact hp.trans hg

private theorem rejoin_group (st : Stepping) (j : Nat) {carried : Bool} :
    (rejoinAttester st j carried).group = st.group := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  split
  · rcases waitVerifying_cases st j with h | ⟨-, h⟩ <;> rw [h] <;> rfl
  · simp only [emit_eq]
    unfold clearRejoinedRound
    dsimp only [Id.run, pure, bind]
    split <;> rw [mootOwed_eq]

private theorem settleStep_no_take (settled : State) (t : Task) (st : Stepping) (hg : st.group = none) :
    (settleStep settled t st).group = none := by
  have he := settleBody_yield settled t st
  unfold settleBody at he
  dsimp only [Id.run, pure, bind] at he
  repeat' split at he
  all_goals
    injection he with he
    rw [← he]
    first
      | exact hg
      | exact (rejoin_group _ _).trans hg
      | exact moveOn_no_take _ _ _ _ _ hg
      | (rw [acceptedMove_eq]; exact moveOn_no_take _ _ _ _ _ hg)

/-- The ordinary attestation pass never installs a member's take. -/
theorem settleAt_no_take (st : Stepping) (j : Nat) (hg : st.group = none) :
    (settleAt st j).group = none := by
  unfold settleAt
  suffices hs : ∀ (xs : List Task) (q : Stepping), q.group = none →
      (xs.foldl (fun x t => settleStep (finishAttested st).s t x) q).group = none from
    hs _ _ ((finishAttested_group st).trans hg)
  intro xs
  induction xs with
  | nil => intro _ h; exact h
  | cons t ts ih => intro q h; exact ih _ (settleStep_no_take _ _ q h)

theorem settlePass_no_take (st : Stepping) (hg : st.group = none) : (settlePass st).group = none := by
  rw [settlePass_eq]
  split
  · exact hg
  · refine C5Reach.forIn_keep (fun q : Stepping => q.group = none) ((finishAttested_group st).trans hg) ?_
    intro t _ q hq
    rw [settleBody_yield]
    exact settleStep_no_take _ _ q hq

/-- info: 'Workflow.SettleAttest.settlePass_no_take' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settlePass_no_take

theorem settleSignOffs_no_take (st : Stepping) (hg : st.group = none) : (settleSignOffs st).group = none :=
  SignOffRest.settleSignOffs_of (fun q => q.group = none) (fun q k c n w p t m hq => by
    rw [acceptedMove_eq]
    exact moveOn_no_take q k c n w hq) st hg

theorem settlePass_reported (st : Stepping) (g : GroupTake) (hg : st.group = some g)
    (hreported : g.reported = true) : (settlePass st).group = some g := by
  have hmark : { g with reported := true } = g := by cases g; simp_all
  rw [settlePass_eq]
  split
  · exact hg
  · refine C5Reach.forIn_keep (fun q : Stepping => q.group = some g) ((finishAttested_group st).trans hg) ?_
    intro t _ q hq
    rw [settleBody_yield]
    have he := settleBody_yield (finishAttested st).s t q
    unfold settleBody at he
    dsimp only [Id.run, pure, bind] at he
    repeat' split at he
    all_goals
      injection he with he
      rw [← he]
      first
        | exact hq
        | exact (rejoin_group _ _).trans hq
        | (rw [acceptedMove_eq, moveOn_group _ _ _ _ _ hq, hmark]; rfl)
        | (rw [moveOn_group _ _ _ _ _ hq, hmark]; rfl)

/-- Full attestation settling preserves a serial stepping, including at a fixpoint. -/
theorem settleAttestations_no_take (st : Stepping) (hg : st.group = none) :
    (settleAttestations st).group = none := by
  have hs : ∀ (fuel : Nat) (q : Stepping), q.group = none → (settleRounds fuel q).group = none := by
    intro fuel
    induction fuel with
    | zero => intro _ h; exact h
    | succ fuel ih =>
      intro q h
      unfold settleRounds
      dsimp only
      split
      · exact settlePass_no_take _ (settleSignOffs_no_take q h)
      · exact ih _ (settlePass_no_take _ (settleSignOffs_no_take q h))
  exact hs _ _ hg

/-- info: 'Workflow.SettleAttest.settleAt_no_take' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleAt_no_take
/-- info: 'Workflow.SettleAttest.settleAttestations_no_take' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleAttestations_no_take

/-! ## The rule -/

/-- doc.go lines 551-561 for the task `T` at index `k` of `st`, its move read on the stepping `X` its settle reached it
with: `T` is the task there, its pass is recorded (`passedFrom X k`: where the merge's gate is read, the gate read on
`X`; then `T`'s wait left; as `AttestFrame` keeps the rest), and from there `T` moves on on `st`'s plan (`MovesFrom`),
carrying its row's report, the phase-finished notice and its run as the step it left reads them (`moveEnding`: no notice
told from the owner's acceptance, a sign-off); the settle's effects `outEffs` go on from the move's, the starts of a move
from the owner's acceptance naming the place before it (`acceptedEffects`, from `X`'s effects on; LEGION, 2026-12-18
00:59Z and 01:16Z), and its task `outT` is the moved task, or that task made done from passed. -/
def MovedOn (st : Stepping) (k : Nat) (outT : Task) (outEffs : List Effect) : Prop :=
  let X := settleAt st k
  let T := st.s.tasks.getD k default
  let step := (stepAt T T.«at»).1
  let ending := moveEnding X.s T step.phase (stepRow st.s T) (entryRun X.s.runs T.id T.«at» step.role).1
  let B := passedFrom X k
  ∃ s' effs, X.s.tasks.getD k default = T ∧ AttestFrame X B ∧ B.s.tasks.getD k default = { T with wait := "" } ∧
    MovesFrom st.s B k (rowHandoff step.phase (stepRow st.s T)) ending.1 ending.2 s' effs ∧
    (∃ l, outEffs = acceptedEffects step.phase T X.effects.length effs ++ l) ∧
    DoneOrSame (s'.tasks.getD k default) outT

/-- What the settle did by `x` to task `k` of `st` that goes back (`Rejoins`: idle, waiting at a step whose work stands,
or waiting before its first join) or moves on. A task goes back only where no task of the stepping its step began with
verifies (`aTaskVerifies`, `rejoinAttester`); where one does, it stays as it was, a passed one waiting for that
verifying (`verifyingHeld`), or made done by a later read of the gate. -/
def Good (st : Stepping) (k : Nat) (x : Stepping) : Prop :=
  (Rejoins st.s (st.s.tasks.getD k default) →
    (stepAt (st.s.tasks.getD k default) (firstAttesting (st.s.tasks.getD k default))).2 = true →
    (aTaskVerifies (settleAt st k).s.tasks = false →
      x.s.tasks.getD k default = Rejoined (st.s.tasks.getD k default) ∧
        ∃ l, x.effects = st.effects ++ l ∧ AsksJoin (st.s.tasks.getD k default) l) ∧
    (aTaskVerifies (settleAt st k).s.tasks = true →
      DoneOrSame (verifyingHeld (st.s.tasks.getD k default)) (x.s.tasks.getD k default))) ∧
  (MovesOn st.s (st.s.tasks.getD k default) →
    if (settleAt st k).group.isSome then
      DoneOrSame ((settleAt st k).s.tasks.getD k default) (x.s.tasks.getD k default)
    else
      ((¬ GateRead (st.s.tasks.getD k default) ∨ GateOpensAt (settleAt st k) k) →
        (∃ l, x.effects = st.effects ++ l ∧ EndsStep st.s (st.s.tasks.getD k default) l) ∧
        MovedOn st k (x.s.tasks.getD k default) x.effects) ∧
      (GateRead (st.s.tasks.getD k default) → ¬ GateOpensAt (settleAt st k) k →
        (x.s.tasks.getD k default).wait = WaitAttestation ∧ (x.s.tasks.getD k default).state ≠ TaskPassed))

theorem running_ne_passed' : TaskRunning ≠ TaskPassed := by decide

theorem MovedOn.frame {st : Stepping} {k : Nat} {xT yT : Task} {xe ye : List Effect} (h : MovedOn st k xT xe)
    (hd : DoneOrSame xT yT) (he : ∃ l, ye = xe ++ l) : MovedOn st k yT ye := by
  obtain ⟨s', effs, h1, h2, h3, h4, ⟨l, hl⟩, h6⟩ := h
  obtain ⟨l', hl'⟩ := he
  exact ⟨s', effs, h1, h2, h3, h4, ⟨l ++ l', by rw [hl', hl, List.append_assoc]⟩, h6.trans hd⟩

theorem Good.frame {st x y : Stepping} {k n : Nat} (h : Good st k x) (hF : Frame n x y) (hkn : k ≠ n) :
    Good st k y := by
  obtain ⟨⟨-, -, -, l', hl'⟩, hd⟩ := hF
  have hdk := hd k hkn
  refine ⟨fun c1 c2 => ⟨fun c3 => ?_, fun c3 => ((h.1 c1 c2).2 c3).trans hdk⟩, fun c => ?_⟩
  · obtain ⟨hx, l, hl, hj⟩ := (h.1 c1 c2).1 c3
    refine ⟨?_, l ++ l', by rw [hl', hl, List.append_assoc], ?_⟩
    · rw [← hx]; exact (hdk.of_ne (by rw [hx]; exact running_ne_passed')).symm ▸ rfl
    · obtain ⟨f, hf, hfj⟩ := hj
      exact ⟨f, List.mem_append_left _ hf, hfj⟩
  · have hm := h.2 c
    by_cases hg : (settleAt st k).group.isSome = true
    · rw [ite_eq_left hg] at hm ⊢
      exact hm.trans hdk
    · rw [ite_eq_right hg] at hm ⊢
      refine ⟨fun g => ?_, fun g1 g2 => ?_⟩
      · obtain ⟨⟨l, hl, f, hf, hfj⟩, hmove⟩ := hm.1 g
        exact ⟨⟨l ++ l', by rw [hl', hl, List.append_assoc], f, List.mem_append_left _ hf, hfj⟩,
          hmove.frame hdk ⟨l', hl'⟩⟩
      · obtain ⟨hw, hs⟩ := hm.2 g1 g2
        have hy := hdk.of_ne hs
        exact ⟨by rw [hy]; exact hw, by rw [hy]; exact hs⟩

theorem rejoin_exact (x : Stepping) (n : Nat) (hn : n < x.s.tasks.length)
    (hi : implements (x.s.tasks.getD n default) = false)
    (hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true)
    (hv : aTaskVerifies x.s.tasks = false) (c : Bool := false) :
    (rejoinAttester x n c).s.tasks.getD n default = Rejoined (x.s.tasks.getD n default) ∧
    ∃ l, (rejoinAttester x n c).effects = x.effects ++ l ∧ AsksJoin (x.s.tasks.getD n default) l := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  generalize hT : x.s.tasks.getD n default = T at hi hok
  generalize hS : stepAt T (firstAttesting T) = p at hok
  obtain ⟨step, ok⟩ := p
  dsimp only at hok
  subst hok
  simp only [hi, hv, Bool.not_true, Bool.or_false, Bool.false_eq_true, ↓reduceIte]
  have hl : n < (mootOwed x (fun o => o.task == T.id) Core.EntrySuperseded).s.tasks.length := by
    rw [mootOwed_tasks]; exact hn
  refine ⟨?_, ?_⟩
  · simp only [emit, putTask, clearRejoinedRound_eq]
    rw [getD_set_self hl]
    rfl
  · obtain ⟨l, hl', hf⟩ := emit_effect (a := x) (b := clearRejoinedRound
      { mootOwed x (fun o => o.task == T.id) Core.EntrySuperseded with
        s.tasks := putTask (mootOwed x (fun o => o.task == T.id) Core.EntrySuperseded).s.tasks n
          { T with
            «at» := firstAttesting T, state := TaskRunning, wait := WaitJoin, pass := T.pass + 1,
            joinAttempt := T.joinAttempt + 1 },
        s.runningAgents := (forgetRunningAgent (mootOwed x (fun o => o.task == T.id) Core.EntrySuperseded) T.id).s.runningAgents }
      { T with «at» := firstAttesting T, state := TaskRunning, wait := WaitJoin, pass := T.pass + 1,
               joinAttempt := T.joinAttempt + 1 } (firstAttesting T) step)
      (by rw [clearRejoinedRound_eq, mootOwed_eq]; exact ⟨_, rfl⟩) _
    exact ⟨l, hl', _, hf, rfl, rfl, rfl, rfl⟩

/-- doc.go lines 654-656, the rejoin of the task at index `k` from the stepping `X`: each task owed for it mooted as
entry superseded; then it is back at its first attesting place, running, waiting for its join, its Pass and
JoinAttempt raised; that place's round is cleared as an entry clears it, each row of its role there keeping of its
report the completion's time and verdict alone (`rejoinedRow`), and at a reviewer's step no linked pull request keeping
a decision (LEGION 2026-12-19 11:30:16Z); then its join is asked at that place, from where it stood, or, `carried`,
keeping the start its row holds. While a task of `X` verifies (`aTaskVerifies`), it stays where it stands, carried or
not, a passed task or one waiting for its attestation waiting for that verifying (`waitVerifying`): nothing re-attests
while a task verifies (LEGION's rule). -/
def rejoinedFrom (X : Stepping) (k : Nat) (carried : Bool := false) : Stepping :=
  if aTaskVerifies X.s.tasks then waitVerifying X k else
  let T := X.s.tasks.getD k default
  let owedT := X.s.owed.filter fun o => o.task == T.id
  let L := lastAfter X.s.lastEffect owedT
  let step := (stepAt T (firstAttesting T)).1
  { s := { X.s with
      tasks := X.s.tasks.set k (Rejoined T), owed := X.s.owed.filter (fun o => !(o.task == T.id)), lastEffect := L + 1,
      rows := X.s.rows.map (fun row => if row.task == T.id && row.place == firstAttesting T && row.role == step.role
        then rejoinedRow row step.phase else row),
      runningAgents := (forgetRunningAgent X T.id).s.runningAgents,
      linked := if step.role == Reviewer then withoutLinkedDecisions X.s.linked else X.s.linked },
    effects := X.effects ++ emitted (mootOf X.s.issue Core.EntrySuperseded) X.s.lastEffect owedT ++
      [{ (default : Effect) with
          id := L + 1, kind := EffectJoin,
          join := { task := T.id, attempt := T.joinAttempt + 1, role := step.role, place := firstAttesting T,
                    phase := step.phase, «from» := if carried then "" else standing T,
                    reason := if carried then "" else rejoinReason, carried } }],
    «at» := X.«at», group := X.group, carry := X.carry }

/-- While a task of `x` verifies, the rejoin of a task that implements nothing, whose first attesting place is on its
line, carried or not, is the wait for that verifying (`waitVerifying`). -/
theorem rejoin_verifying (x : Stepping) (n : Nat) {c : Bool} (hi : implements (x.s.tasks.getD n default) = false)
    (hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true)
    (hv : aTaskVerifies x.s.tasks = true) : rejoinAttester x n c = waitVerifying x n := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  generalize hT : x.s.tasks.getD n default = T at hi hok ⊢
  generalize hS : stepAt T (firstAttesting T) = p at hok ⊢
  obtain ⟨step, ok⟩ := p
  dsimp only at hok ⊢
  subst hok
  (simp only [hi, hv, Bool.not_true, Bool.or_false, Bool.false_eq_true, ↓reduceIte]) <;> rfl

theorem rejoinedFrom_verifying (x : Stepping) (n : Nat) {c : Bool} (hv : aTaskVerifies x.s.tasks = true) :
    rejoinedFrom x n c = waitVerifying x n := by
  unfold rejoinedFrom
  (simp only [hv, ↓reduceIte]) <;> rfl

theorem rejoin_full (x : Stepping) (n : Nat) {c : Bool} (hi : implements (x.s.tasks.getD n default) = false)
    (hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true) :
    rejoinAttester x n c = rejoinedFrom x n c := by
  cases hv : aTaskVerifies x.s.tasks
  · unfold rejoinAttester rejoinedFrom
    dsimp only [Id.run, pure, bind]
    generalize hT : x.s.tasks.getD n default = T at hi hok ⊢
    generalize hS : stepAt T (firstAttesting T) = p at hok ⊢
    obtain ⟨step, ok⟩ := p
    dsimp only at hok ⊢
    subst hok
    simp only [hi, hv, Bool.not_true, Bool.or_false, Bool.false_eq_true, ↓reduceIte, emit_eq, mootOwed_eq, putTask,
      forgetRunningAgent_left, clearRejoinedRound_eq, List.append_assoc, List.singleton_append]
    rfl
  · rw [rejoin_verifying x n hi hok hv, rejoinedFrom_verifying x n hv]

theorem rejoin_noop (x : Stepping) (n : Nat) {c : Bool}
    (hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = false) :
    rejoinAttester x n c = x := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  generalize x.s.tasks.getD n default = T at hok ⊢
  generalize stepAt T (firstAttesting T) = p at hok ⊢
  obtain ⟨step, ok⟩ := p
  dsimp only at hok ⊢
  subst hok
  simp

/-- While a task of `x` verifies, the rejoin moves nothing: it is `x`, or the wait for that verifying. -/
theorem rejoin_of_verifying (x : Stepping) (n : Nat) (hv : aTaskVerifies x.s.tasks = true) (c : Bool := false) :
    rejoinAttester x n c = x ∨ rejoinAttester x n c = waitVerifying x n := by
  cases hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2
  · exact Or.inl (rejoin_noop x n hok)
  cases hi : implements (x.s.tasks.getD n default)
  · exact Or.inr (rejoin_verifying x n hi hok hv)
  · left
    unfold rejoinAttester
    dsimp only [Id.run, pure, bind]
    generalize x.s.tasks.getD n default = T at hi ⊢
    generalize stepAt T (firstAttesting T) = p
    obtain ⟨step, ok⟩ := p
    dsimp only
    simp [hi]

/-- No pass of the attestation settle writes a verifying task: the finish takes passed tasks, a rejoin of a stepping a
task of which verifies leaves the task or holds a passed or waiting one, and a move takes a running one. -/
theorem settlePass_verifying (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) {j : Nat}
    (hv : (st.s.tasks.getD j default).state = TaskVerifying) :
    (settlePass st).s.tasks.getD j default = st.s.tasks.getD j default := by
  have hnp : ∀ {T : Task}, T.state = TaskVerifying → T.state ≠ TaskPassed := by
    intro T h
    rw [h]
    decide
  have key : ∀ (x y : Stepping) (n : Nat), Frame n x y → (x.s.tasks.getD j default).state = TaskVerifying →
      (n = j → y.s.tasks.getD j default = x.s.tasks.getD j default) →
      y.s.tasks.getD j default = x.s.tasks.getD j default := by
    intro x y n hF hxv hnj
    by_cases h : n = j
    · exact hnj h
    · rcases hF.2 j (Ne.symm h) with e | ⟨hp, -⟩
      · exact e
      · exact absurd hp (hnp hxv)
  unfold settlePass
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  · have hW := whole_finishAttested st
    have hf : (finishAttested st).s.tasks.getD j default = st.s.tasks.getD j default := by
      rcases hW.2 j with e | ⟨hp, -⟩
      · exact e
      · exact absurd hp (hnp hv)
    have h0 : Inv st (finishAttested st).s.tasks 0 (finishAttested st) := by
      obtain ⟨⟨ha, hm, hid, l, hl⟩, hd⟩ := hW
      refine ⟨⟨ha, hm, hid, l, hl, fun k => ?_⟩, fun k _ => DoneOrSame.refl _⟩
      rcases hd k with h | ⟨hp, h⟩
      · exact Or.inl h
      · exact Or.inr (Or.inl ⟨hp, h⟩)
    refine (forIn_pos (P := fun n x => Inv st (finishAttested st).s.tasks n x ∧
        x.s.tasks.getD j default = st.s.tasks.getD j default) _ _ _ ⟨h0, hf⟩ ?_).2
    intro n hn x hx
    obtain ⟨hxI, hxj⟩ := hx
    have hids : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
    have hxl : n < x.s.tasks.length := by
      rw [length_of_ids hxI.1.2.2.1, ← length_of_ids hids]; exact hn
    have hxN : (x.s.tasks.map (·.id)).Nodup := by rw [hxI.1.2.2.1]; exact hN
    have hti : taskIndex x.s.tasks ((finishAttested st).s.tasks.getD n default).id = (n, true) := by
      rw [← getD_id (hxI.1.2.2.1.trans hids.symm) n]
      exact taskIndex_nodup hxN hxl
    have hxv : (x.s.tasks.getD j default).state = TaskVerifying := by rw [hxj]; exact hv
    have hrej : ∀ c, (rejoinAttester x n c).s.tasks.getD j default = x.s.tasks.getD j default := fun c =>
      key _ _ n (rejoin_frame x n c).1 hxv fun hnj => by
        rw [← hnj] at hxv ⊢
        have hav : aTaskVerifies x.s.tasks = true := by
          cases h : aTaskVerifies x.s.tasks
          · exfalso
            have hmem : x.s.tasks.getD n default ∈ x.s.tasks := by
              simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hxl, Option.getD_some]
              exact List.getElem_mem hxl
            exact aTaskVerifies_eq_false.mp h _ hmem hxv
          · rfl
        have h1 : (TaskVerifying == TaskPassed) = false := by decide
        have h2 : (TaskVerifying == TaskRunning) = false := by decide
        have hnh : holdable (x.s.tasks.getD n default) = false := by
          unfold holdable
          rw [hxv, h1, h2]
          simp
        rcases rejoin_of_verifying x n hav c with e | e
        · rw [e]
        · rw [e, waitVerifying_of_not_holdable x n (Or.inl hnh)]
    try dsimp only
    rw [hti]
    try dsimp only
    split
    · exact ⟨_, rfl, rejoin_step hxI (fun _ _ _ _ => hW.2 n), (hrej _).trans hxj⟩
    split
    · exact ⟨_, rfl, hxI.skip, hxj⟩
    rename_i hB
    obtain ⟨hr, hw⟩ := guard_bools hB
    have hS := hW.2
    have hmove : ∀ c e w, (moveOn x n c e w).s.tasks.getD j default = x.s.tasks.getD j default :=
      fun c e w => key _ _ n (moveOn_frame x n c e w hxl hxN).1 hxv fun hnj => by
        exfalso
        rw [← hnj] at hf hv
        rw [hf, hv] at hr
        exact absurd hr (by decide)
    repeat' split
    all_goals refine ⟨_, rfl, ?_⟩
    all_goals first
      | with_reducible exact ⟨hxI.skip, hxj⟩
      | with_reducible exact ⟨rejoin_step hxI (fun _ _ _ _ => hS n), (hrej _).trans hxj⟩
      | with_reducible exact ⟨move_step hxI hS hxl hxN hr hw _ _ _ (moveEnding_task _ _ _ _ _),
          (hmove _ _ _).trans hxj⟩
      | exact ⟨(move_step hxI hS hxl hxN hr hw _ _ _ (moveEnding_task _ _ _ _ _)).acceptedMove hxI.len _ _,
          by rw [acceptedMove_s]; exact (hmove _ _ _).trans hxj⟩

/-- No pass of the settle, no sign-off pass, nor the settle, writes a verifying task: each pass keeps it
(`settlePass_verifying`), and the sign-off pass moves only a task that runs at its acceptance (`settled_signOffs`). -/
theorem settleAttestations_verifying (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) {j : Nat}
    (hv : (st.s.tasks.getD j default).state = TaskVerifying) :
    (settleAttestations st).s.tasks.getD j default = st.s.tasks.getD j default :=
  (SettleRepeat.settle_inv_of
    (fun x => (x.s.tasks.map (·.id)).Nodup ∧ x.s.tasks.getD j default = st.s.tasks.getD j default)
    (fun x ⟨hxN, hxj⟩ => by
      have hxv : (x.s.tasks.getD j default).state = TaskVerifying := by rw [hxj]; exact hv
      refine ⟨by rw [(settled_pass x hxN).2.2.1]; exact hxN, ?_⟩
      rw [settlePass_verifying _ hxN hxv, hxj])
    (fun x ⟨hxN, hxj⟩ => by
      have hxv : (x.s.tasks.getD j default).state = TaskVerifying := by rw [hxj]; exact hv
      refine ⟨by rw [SignOffRest.settleSignOffs_ids x hxN]; exact hxN, ?_⟩
      obtain ⟨-, -, -, m, -, hM⟩ := settled_signOffs x hxN
      rcases hM j with (e | ⟨hp, -⟩) | ⟨hA, -⟩
      · rw [e, hxj]
      · rw [hxv] at hp
        exact absurd hp (by decide)
      · have hr : (x.s.tasks.getD j default).state = TaskRunning := hA.1
        rw [hxv] at hr
        exact absurd hr (by decide))
    st ⟨hN, rfl⟩).2

theorem moveOn_held (x : Stepping) (n : Nat) (c : Handoff) (e : Notice) (w : StepRecord)
    (hb : (passAttested x n).1 = true) (hw : (x.s.tasks.getD n default).wait = WaitAttestation)
    (hg : x.group = none) :
    moveOn x n c e w = (passAttested x n).2 := by
  have hwt : ((x.s.tasks.getD n default).wait == WaitAttestation) = true := by rw [hw]; rfl
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  simp only [hg]
  rw [hwt]
  generalize passAttested x n = p at hb ⊢
  obtain ⟨held, B⟩ := p
  dsimp only at hb ⊢
  subst hb
  simp

/-- doc.go lines 551-569 for the task `T` at index `k` of the settle's input `st` that waits at a step whose work stands,
from the stepping `X` to `Y`: where the merge's gate is not read, or opens on `X`, its pass is recorded (`passedFrom X
k`: where the gate is read, the gate read on `X`; then `T`'s wait left) and it moves on from there on `st`'s plan
carrying its row's report, the step it left ended (`moveEnding`: no notice told from the owner's acceptance, a sign-off),
at `X`'s time (`MovesFrom`), the starts of a move from the owner's acceptance naming the place before it
(`acceptedEffects`, from `X`'s effects on; LEGION, 2026-12-18 00:59Z and 01:16Z); where the gate is read and shut on
`X`, the pass is held: the gate read on `X`, nothing else moves and nothing else is told, then `T` waits for
attestation, which withdraws the starts still owed at its place (LEGION, 2026-12-16 17:05Z; `HeldMove`). -/
def MovedStep (st : Stepping) (k : Nat) (X Y : Stepping) : Prop :=
  let T := st.s.tasks.getD k default
  let step := (stepAt T T.«at»).1
  let ending := moveEnding X.s T step.phase (stepRow st.s T) (entryRun X.s.runs T.id T.«at» step.role).1
  let B := passedFrom X k
  match X.group with
  | some g => Y = { X with group := some { g with reported := true } }
  | none =>
    let out := moveOn X k (rowHandoff step.phase (stepRow st.s T)) ending.1 ending.2
    ((¬ GateRead T ∨ GateOpensAt X k) →
      AttestFrame X B ∧ B.s.tasks.getD k default = { T with wait := "" } ∧ Y.«at» = X.«at» ∧
        ∃ effs, MovesFrom st.s B k (rowHandoff step.phase (stepRow st.s T)) ending.1 ending.2 Y.s effs ∧
          Y.effects = acceptedEffects step.phase T X.effects.length effs ∧
          Y.group = out.group ∧ Y.carry = out.carry) ∧
    (GateRead T → ¬ GateOpensAt X k →
      (∃ M, AttestFrame X M ∧ Y = waitAttestation M k) ∧ (Y.s.tasks.getD k default).wait = WaitAttestation ∧
        (Y.s.tasks.getD k default).state ≠ TaskPassed ∧ HeldMove X k Y)

/-- One task's pass of doc.go's "To settle the attestations", at index `k` of the input `st`, from stepping `X`
to `Y`. A task that goes back by `Rejoins` rejoins (`rejoinedFrom`), carried for `RejoinsUnjoined`, or stays if
it has no attesting place. A task that moves on does so by `MovedStep`. All other tasks are left unchanged. -/
def SettleStep (st : Stepping) (k : Nat) (X Y : Stepping) : Prop :=
  let T := st.s.tasks.getD k default
  (Rejoins st.s T →
    ((stepAt T (firstAttesting T)).2 = true → Y = rejoinedFrom X k (decide (RejoinsUnjoined st.s T))) ∧
    ((stepAt T (firstAttesting T)).2 = false → Y = X)) ∧
  (MovesOn st.s T → MovedStep st k X Y) ∧
  (¬ Rejoins st.s T → ¬ MovesOn st.s T → Y = X)

theorem idle_c1 {s : State} {T : Task} (h : RejoinsIdle s T) :
    (!implements T && (joinInputs s.tasks T).2 &&
      (T.state == TaskPassed || T.state == TaskRunning && T.wait == "" && !T.joinBlocked) &&
      !joinedCurrent s.tasks T && T.«at» != 0) = true := by
  obtain ⟨hi, hj, hc, hs, h0⟩ := h
  unfold JoinReady at hj
  simp only [hi, hj, hc, Bool.not_false, Bool.true_and, Bool.and_true]
  rcases hs with hs | ⟨hs, hw, hb⟩
  · simp [hs, h0]
  · simp [hs, hw, hb, h0]

theorem waiting_c1 {s : State} {T : Task} (hr : T.state = TaskRunning) (hw : T.wait = WaitAttestation) :
    (!implements T && (joinInputs s.tasks T).2 &&
      (T.state == TaskPassed || T.state == TaskRunning && T.wait == "" && !T.joinBlocked) &&
      !joinedCurrent s.tasks T && T.«at» != 0) = false := by
  have h1 : (TaskRunning == TaskPassed) = false := by decide
  have h2 : (WaitAttestation == "") = false := by decide
  simp [hr, hw, h1, h2]

theorem settled_guard {s : State} {T : Task} (h : WaitsSettled s T) :
    (T.state != TaskRunning || T.wait != WaitAttestation || !(joinInputs s.tasks T).2 || !(stepAt T T.«at»).2) =
      false := by
  obtain ⟨hr, hw, hj, ho, -⟩ := h
  unfold JoinReady at hj
  simp [hr, hw, hj, ho]

theorem stands_r1 {s : State} {T : Task} (h : WorkStandsDoc s T) :
    ((stepRow s T).completed == 0 &&
      ((stepRow s T).decision.state != DecisionApproved || (stepRow s T).decision.person)) = false := by
  rcases h with h | ⟨h1, h2⟩
  · simp [h]
  · simp [h1, h2]

theorem waiting_r2 {s : State} {T : Task} (h : RejoinsWaiting s T) :
    (!implements T && ((stepRow s T).verdict == VerdictFail ||
      (stepRow s T).decision.state == DecisionChangesRequested || unreported (stepRow s T) ||
      !joinedCurrent s.tasks T)) = true := by
  obtain ⟨hi, -, hr⟩ := h
  unfold WorkRejected WorkUnreported at hr
  rcases hr with (h | h) | h | h <;> simp [hi, h]

theorem moves_r2 {s : State} {T : Task} (h : MovesOn s T) :
    (!implements T && ((stepRow s T).verdict == VerdictFail ||
      (stepRow s T).decision.state == DecisionChangesRequested || unreported (stepRow s T) ||
      !joinedCurrent s.tasks T)) = false := by
  obtain ⟨-, hn, -⟩ := h
  unfold WorkRejected WorkUnreported at hn
  cases hi : implements T
  · simp only [Bool.not_false, Bool.true_and]
    by_cases h1 : (stepRow s T).verdict = VerdictFail
    · exact absurd ⟨hi, Or.inl (Or.inl h1)⟩ hn
    · by_cases h2 : (stepRow s T).decision.state = DecisionChangesRequested
      · exact absurd ⟨hi, Or.inl (Or.inr h2)⟩ hn
      · cases h4 : unreported (stepRow s T)
        · cases h3 : joinedCurrent s.tasks T
          · exact absurd ⟨hi, Or.inr (Or.inr h3)⟩ hn
          · simp [h1, h2, h4]
        · exact absurd ⟨hi, Or.inr (Or.inl h4)⟩ hn
  · simp

theorem moves_r3 {s : State} {T : Task} (h : MovesOn s T) :
    ((stepAt T T.«at»).1.phase == Reviewing && !onMain T &&
      !((stepRow s T).decision.state == DecisionApproved && (stepRow s T).decision.head == T.pullHead &&
        (!(stepRow s T).decision.person || (stepRow s T).commit != "" || (stepRow s T).record != ""))) = false := by
  obtain ⟨-, -, hl⟩ := h
  unfold ReviewLets at hl
  by_cases hp : (stepAt T T.«at»).1.phase = Reviewing
  · cases hm : onMain T
    · obtain ⟨h1, h2, h3⟩ := hl hp hm
      cases hpe : (stepRow s T).decision.person
      · simp [h1, h2, hpe]
      · rcases h3 hpe with h3 | h3 <;> simp [h1, h2, hpe, h3]
    · simp
  · simp [hp]

theorem idle_of_c1 {s : State} {T : Task}
    (h : (!implements T && (joinInputs s.tasks T).2 &&
      (T.state == TaskPassed || T.state == TaskRunning && T.wait == "" && !T.joinBlocked) &&
      !joinedCurrent s.tasks T && T.«at» != 0) = true) : RejoinsIdle s T := by
  simp only [Bool.and_eq_true, Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, bne_iff_ne, ne_eq] at h
  obtain ⟨⟨⟨⟨hi, hj⟩, hs⟩, hc⟩, h0⟩ := h
  refine ⟨hi, hj, hc, ?_, h0⟩
  rcases hs with hs | ⟨⟨hs, hw⟩, hb⟩
  · exact Or.inl hs
  · exact Or.inr ⟨hs, hw, hb⟩

theorem guard_parts {s : State} {T : Task}
    (h : (T.state != TaskRunning || T.wait != WaitAttestation || !(joinInputs s.tasks T).2 ||
      !(stepAt T T.«at»).2) = false) :
    T.state = TaskRunning ∧ T.wait = WaitAttestation ∧ JoinReady s T ∧ (stepAt T T.«at»).2 = true := by
  simp only [Bool.or_eq_false_iff, bne_eq_false_iff_eq, Bool.not_eq_false'] at h
  exact ⟨h.1.1.1, h.1.1.2, h.1.2, h.2⟩

theorem stands_of_r1 {s : State} {T : Task}
    (h : ((stepRow s T).completed == 0 &&
      ((stepRow s T).decision.state != DecisionApproved || (stepRow s T).decision.person)) = false) :
    WorkStandsDoc s T := by
  by_cases hc : (stepRow s T).completed = 0
  · right
    simp only [hc, beq_self_eq_true, Bool.true_and, Bool.or_eq_false_iff, bne_eq_false_iff_eq] at h
    exact ⟨h.1, by simpa using h.2⟩
  · exact Or.inl hc

theorem lets_of_r3 {s : State} {T : Task}
    (h : ((stepAt T T.«at»).1.phase == Reviewing && !onMain T &&
      !((stepRow s T).decision.state == DecisionApproved && (stepRow s T).decision.head == T.pullHead &&
        (!(stepRow s T).decision.person || (stepRow s T).commit != "" || (stepRow s T).record != ""))) = false) :
    ReviewLets s T := by
  intro hp hm
  simp only [hp, hm, beq_self_eq_true, Bool.true_and, Bool.not_false, Bool.not_eq_false', Bool.and_eq_true,
    beq_iff_eq, Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq] at h
  obtain ⟨⟨h1, h2⟩, h3⟩ := h
  refine ⟨h1, h2, fun hpe => ?_⟩
  rcases h3 with (h3 | h3) | h3
  · rw [hpe] at h3; exact absurd h3 (by decide)
  · exact Or.inl h3
  · exact Or.inr h3

theorem waiting_of_r2 {s : State} {T : Task} (hw : WaitsSettled s T)
    (h : (!implements T && ((stepRow s T).verdict == VerdictFail ||
      (stepRow s T).decision.state == DecisionChangesRequested || unreported (stepRow s T) ||
      !joinedCurrent s.tasks T)) = true) :
    RejoinsWaiting s T := by
  simp only [Bool.and_eq_true, Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq] at h
  obtain ⟨hi, hr⟩ := h
  refine ⟨hi, hw, ?_⟩
  unfold WorkRejected WorkUnreported
  rcases hr with (h | h) | h
  · exact Or.inl h
  · exact Or.inr (Or.inl h)
  · exact Or.inr (Or.inr h)

theorem moves_of_r2 {s : State} {T : Task} (hw : WaitsSettled s T) (hl : ReviewLets s T)
    (h : (!implements T && ((stepRow s T).verdict == VerdictFail ||
      (stepRow s T).decision.state == DecisionChangesRequested || unreported (stepRow s T) ||
      !joinedCurrent s.tasks T)) = false) :
    MovesOn s T := by
  refine ⟨hw, fun ⟨hi, hr⟩ => ?_, hl⟩
  have := waiting_r2 ⟨hi, hw, hr⟩
  rw [h] at this
  exact Bool.noConfusion this

/-! ## A wait for attestation before a first join (LEGION 2026-12-19 11:30:16Z, option (a)) -/

/-- A task waiting for attestation before its first join meets the pass's skip guard: its work does not stand. -/
theorem unjoined_r1 {s : State} {T : Task} (h : RejoinsUnjoined s T) :
    ((stepRow s T).completed == 0 &&
      ((stepRow s T).decision.state != DecisionApproved || (stepRow s T).decision.person)) = true := by
  cases hb : ((stepRow s T).completed == 0 &&
      ((stepRow s T).decision.state != DecisionApproved || (stepRow s T).decision.person))
  · exact absurd (stands_of_r1 hb) h.2.2.2.2.2.2.1
  · rfl

/-- ... and the clause's guard: it implements nothing, has no joined head, and no run at its first attesting place. -/
theorem unjoined_u {s : State} {T : Task} (h : RejoinsUnjoined s T) :
    (!implements T && T.joinedHead == "" && !(latestRunAt s.runs T.id (firstAttesting T)).2) = true := by
  simp [h.1, h.2.1, h.2.2.2.2.2.2.2]

/-- ... and the pass's wait guard: it runs, waits for attestation, its join is ready and its place is on its line. -/
theorem unjoined_guard {s : State} {T : Task} (h : RejoinsUnjoined s T) :
    (T.state != TaskRunning || T.wait != WaitAttestation || !(joinInputs s.tasks T).2 || !(stepAt T T.«at»).2) =
      false := by
  obtain ⟨-, -, hr, hw, hj, ho, -, -⟩ := h
  unfold JoinReady at hj
  simp [hr, hw, hj, ho]

/-- A task past the pass's wait guard, its work not standing, that meets the clause's guard waits for attestation before
its first join. -/
theorem unjoined_of {s : State} {T : Task} (hr : T.state = TaskRunning) (hw : T.wait = WaitAttestation)
    (hj : JoinReady s T) (ho : (stepAt T T.«at»).2 = true)
    (h1 : ((stepRow s T).completed == 0 &&
      ((stepRow s T).decision.state != DecisionApproved || (stepRow s T).decision.person)) = true)
    (hu : (!implements T && T.joinedHead == "" && !(latestRunAt s.runs T.id (firstAttesting T)).2) = true) :
    RejoinsUnjoined s T := by
  simp only [Bool.and_eq_true, Bool.not_eq_true', beq_iff_eq] at hu
  refine ⟨hu.1.1, hu.1.2, hr, hw, hj, ho, fun hs => ?_, hu.2⟩
  rw [stands_r1 hs] at h1
  exact Bool.false_ne_true h1

/-- A task waiting for attestation before its first join is in no other case of the rule: the stale join's rejoin reads a
task with no wait, and the rejoin at a step whose work stands and the move on each read a work that stands. -/
theorem unjoined_not {s : State} {T : Task} (h : RejoinsUnjoined s T) :
    ¬ RejoinsIdle s T ∧ ¬ RejoinsWaiting s T ∧ ¬ MovesOn s T := by
  obtain ⟨-, -, hr, hw, -, -, hn, -⟩ := h
  refine ⟨fun c => ?_, fun c => hn c.2.1.2.2.2.2, fun c => hn c.1.2.2.2.2⟩
  rcases c.2.2.2.1 with hp | ⟨-, hw', -⟩
  · rw [hr] at hp; exact absurd hp (by decide)
  · rw [hw] at hw'; exact absurd hw' (by decide)

/-! ## Where a task is made done -/

theorem getD_set_other {l : List Task} {i j : Nat} {x : Task} (h : j ≠ i) :
    (l.set i x).getD j default = l.getD j default := by
  simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm h)]

theorem mergeAttested_tasks (st : Stepping) (ti : Nat) :
    (mergeAttested st ti).2.s.tasks = (finishAttested st).s.tasks := by
  rw [mergeAttested_reads]
  dsimp only
  split
  · rfl
  show (queueAttestationRead (finishAttested st) (finishAttested st).s
    ((finishAttested st).s.tasks.getD ti default)).s.tasks = _
  rcases queue_state (finishAttested st) (finishAttested st).s ((finishAttested st).s.tasks.getD ti default)
    with h | h <;> rw [h]

theorem waitAttestation_other (st : Stepping) {j k : Nat} (hk : k ≠ j) :
    (waitAttestation st j).s.tasks.getD k default = st.s.tasks.getD k default := by
  rw [waitAttestation_setTasks, getD_set_other hk]

/-- In the pass of a task waiting for its attestation, every other task is left, or, where the merge's gate is read,
is the task the gate's rounds on the stepping leave. -/
theorem passAttested_other (x : Stepping) (j : Nat) (hw : (x.s.tasks.getD j default).wait = WaitAttestation)
    {k : Nat} (hk : k ≠ j) :
    (passAttested x j).2.s.tasks.getD k default = x.s.tasks.getD k default ∨
    (GateRead (x.s.tasks.getD j default) ∧
      (passAttested x j).2.s.tasks.getD k default = (finishAttested x).s.tasks.getD k default) := by
  rw [passAttested_eq, recordThen_eq, passRecorded_waiting x j hw]
  dsimp only
  rw [passGate_eq, put_self]
  have hM := mergeAttested_tasks x j
  generalize mergeAttested x j = M at hM ⊢
  split
  · rename_i hc
    have hR : GateRead (x.s.tasks.getD j default) := by
      have ha : x.s.attests = true := by
        simp only [Bool.and_eq_true] at hc
        exact hc.1.1.1
      exact (gateRead_bool x _ ha).mp hc
    right
    refine ⟨hR, ?_⟩
    split
    · show (waitAttestation M.2 j).s.tasks.getD k default = _
      rw [waitAttestation_other _ hk, hM]
    · split
      · show (putTask M.2.s.tasks j _).getD k default = _
        rw [putTask, getD_set_other hk, hM]
      · show M.2.s.tasks.getD k default = _
        rw [hM]
  · left
    split
    · show (putTask x.s.tasks j _).getD k default = _
      rw [putTask, getD_set_other hk]
    · rfl

/-- An entry writes the entered task's place in the task list only. -/
theorem entry_tasks {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) : ∃ X : Task, s'.tasks = B.s.tasks.set i X := by
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → s'.tasks = next.tasks :=
    fun ho => by rw [ho.1]
  have hG := entry_group_tasks h
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, -⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · cases hg : (grouped T' && isStepPlace T' T'.«at»)
      · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
        · exact ⟨_, hout (h3 hh hc hg ha)⟩
        · refine by_prop (h4 hh hc hg ha)
            (fun hb => And.intro (h5 hh hc hg ha hb) (And.intro (h6 hh hc hg ha hb) (h7 hh hc hg ha hb)))
            (fun ho => ⟨_, hout ho⟩) (fun hr => ?_)
          obtain ⟨i5, i6, i7⟩ := hr
          refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => ⟨_, hout ho⟩) (fun hr => ?_)
          obtain ⟨j6, j7⟩ := hr
          exact by_bool j6 j7 (fun ho => ⟨_, hout ho⟩) (fun ho => ⟨_, hout ho⟩)
      · exact ⟨_, hG hh hc hg⟩
    · exact ⟨_, hout (h2 hh hc)⟩
  · exact ⟨_, hout (h1 hh)⟩

/-- A move from `B` of the task at index `k` leaves every other task of `B`. -/
theorem movesFrom_other {s : State} {B : Stepping} {k : Nat} {c : Handoff} {e : Notice} {w : StepRecord}
    {s' : State} {effs : List Effect} (h : MovesFrom s B k c e w s' effs) {j : Nat} (hj : j ≠ k) :
    s'.tasks.getD j default = B.s.tasks.getD j default := by
  unfold MovesFrom at h
  dsimp only at h
  by_cases hl : (B.s.tasks.getD k default).«at» + 1 > Int64.ofNat (B.s.tasks.getD k default).line.length
  · rw [(h.1 hl).1]
    exact getD_set_other hj
  · obtain ⟨X, hX⟩ := entry_tasks (h.2 hl)
    rw [hX, getD_set_other hj]
    rfl

/-- A move on of a task waiting for its attestation leaves every other task, or, where the merge's gate is read,
leaves it as the gate's rounds on the stepping at the move leave it. -/
theorem moveOn_other (x : Stepping) (j : Nat) (c : Handoff) (e : Notice) (w : StepRecord)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation) {k : Nat} (hk : k ≠ j) :
    (moveOn x j c e w).s.tasks.getD k default = x.s.tasks.getD k default ∨
    (GateRead (x.s.tasks.getD j default) ∧
      (moveOn x j c e w).s.tasks.getD k default = (finishAttested x).s.tasks.getD k default) := by
  cases hg : x.group
  case some g =>
    rw [moveOn_group x j c e w hg]
    exact Or.inl rfl
  have hP := passAttested_other x j hw hk
  cases hb : (passAttested x j).1
  · have hM := moveOn_moves x j c e w (s := x.s) (passAttested_attests x j) hj hN hb
    simp only [hg, Option.isSome_none, Bool.false_eq_true, ↓reduceIte] at hM
    rw [movesFrom_other hM hk]
    exact hP
  · rw [moveOn_held x j c e w hb hw hg]
    exact hP

theorem DoneInv.start (st : Stepping) : DoneInv st (finishAttested st) := by
  intro k hd _
  left
  rw [← finishAttested_tasks]
  exact hd

theorem DoneInv.rejoin {st x : Stepping} {n : Nat} {c : Bool} (h : DoneInv st x) (hn : n < x.s.tasks.length)
    (hi : implements (x.s.tasks.getD n default) = false) : DoneInv st (rejoinAttester x n c) := by
  cases hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2
  · rw [rejoin_noop x n hok]
    exact h
  cases hv : aTaskVerifies x.s.tasks
  case true =>
    rw [rejoin_verifying x n hi hok hv]
    intro k hd hnd
    rcases waitVerifying_getD x n k with e | ⟨-, -, hp, e⟩
    · rw [e] at hd
      exact h k hd hnd
    · rw [e] at hd
      have hd' : (x.s.tasks.getD k default).state = TaskDone := hd
      unfold holdable at hp
      simp only [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at hp
      rcases hp with hp | ⟨hp, -⟩ <;> rw [hp] at hd' <;> exact absurd hd' (by decide)
  · rw [rejoin_full x n hi hok]
    intro k hd hnd
    unfold rejoinedFrom at hd
    simp only [hv, Bool.false_eq_true, ↓reduceIte] at hd
    try dsimp only at hd
    by_cases hkn : k = n
    · subst hkn
      rw [getD_set_self hn] at hd
      exact absurd hd (by show TaskRunning ≠ TaskDone; decide)
    · rw [getD_set_other hkn] at hd
      exact h k hd hnd

theorem DoneInv.move {st x : Stepping} {n : Nat} (h : DoneInv st x) (hX : x = settleAt st n)
    (hxn : x.s.tasks.getD n default = st.s.tasks.getD n default) (hm : MovesOn st.s (st.s.tasks.getD n default))
    (hn : n < st.s.tasks.length) (hxl : n < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (c : Handoff) (e : Notice) (w : StepRecord) : DoneInv st (moveOn x n c e w) := by
  intro k hd hnd
  by_cases hkn : k = n
  · subst hkn
    exact Or.inr (Or.inl hm)
  · have hw : (x.s.tasks.getD n default).wait = WaitAttestation := by rw [hxn]; exact hm.1.2.1
    rcases moveOn_other x n c e w hxl hN hw hkn with h1 | ⟨hg, h1⟩
    · rw [h1] at hd
      exact h k hd hnd
    · refine Or.inr (Or.inr ⟨n, hn, Ne.symm hkn, hm, by rw [← hxn]; exact hg, ?_⟩)
      rw [← finishAttested_tasks, ← hX, ← h1]
      exact hd

/-- The settle's loop after `n` tasks: `Inv` of ProofsSettle.lean, the tasks made done kept, the rows of the tasks
still to come kept, each task before `n` gone back or moved on by the rule, the stepping `settleAt` names, each task
before `n` settled by its step, and each task made done with its origin. -/
def LoopQ (st : Stepping) (n : Nat) (x : Stepping) : Prop :=
  Inv st (finishAttested st).s.tasks n x ∧
  (∀ k, ((finishAttested st).s.tasks.getD k default).state = TaskDone →
    x.s.tasks.getD k default = (finishAttested st).s.tasks.getD k default) ∧
  (∀ k, n ≤ k → k < st.s.tasks.length → RowsOf (st.s.tasks.getD k default).id st x) ∧
  (∀ k, k < n → Good st k x) ∧ x = settleAt st n ∧
  (∀ k, k < n → SettleStep st k (settleAt st k) (settleAt st (k + 1))) ∧ DoneInv st x

theorem LoopQ.chain {st x y : Stepping} {n : Nat} (h : LoopQ st n x) (hy : y = settleAt st (n + 1))
    (hs : SettleStep st n x y) : ∀ k, k < n + 1 → SettleStep st k (settleAt st k) (settleAt st (k + 1)) := by
  intro k hk
  by_cases hkn : k = n
  · subst hkn
    rw [← h.2.2.2.2.1, ← hy]
    exact hs
  · exact h.2.2.2.2.2.1 k (by omega)

theorem LoopQ.skip {st x : Stepping} {n : Nat} (h : LoopQ st n x) (hg : Good st n x)
    (hy : x = settleAt st (n + 1)) (hs : SettleStep st n x x) : LoopQ st (n + 1) x := by
  refine ⟨h.1.skip, h.2.1, fun k hk hkl => h.2.2.1 k (by omega) hkl, fun k hk => ?_, hy, h.chain hy hs,
    h.2.2.2.2.2.2⟩
  by_cases hkn : k = n
  · rw [hkn]; exact hg
  · exact h.2.2.2.1 k (by omega)

theorem LoopQ.step {st x y : Stepping} {n : Nat} (h : LoopQ st n x) (hI : Inv st (finishAttested st).s.tasks (n + 1) y)
    (hF : Frame n x y) (hR : ∀ k, n + 1 ≤ k → k < st.s.tasks.length → RowsOf (st.s.tasks.getD k default).id x y)
    (hd : ((finishAttested st).s.tasks.getD n default).state ≠ TaskDone) (hg : Good st n y)
    (hy : y = settleAt st (n + 1)) (hs : SettleStep st n x y) (hD : DoneInv st y) : LoopQ st (n + 1) y := by
  refine ⟨hI, fun k hk => ?_, fun k hk hkl => (h.2.2.1 k (by omega) hkl).trans (hR k hk hkl), fun k hk => ?_, hy,
    h.chain hy hs, hD⟩
  · have hkn : k ≠ n := fun e => hd (e ▸ hk)
    have hx := h.2.1 k hk
    rw [← hx]
    exact (hF.2 k hkn).of_ne (by rw [hx, hk]; exact done_ne_passed)
  · by_cases hkn : k = n
    · rw [hkn]; exact hg
    · exact (h.2.2.2.1 k (by omega)).frame hF hkn

theorem ids_ne {l : List Task} (hN : (l.map (·.id)).Nodup) {i j : Nat} (hi : i < l.length) (hj : j < l.length)
    (hij : i ≠ j) : (l.getD i default).id ≠ (l.getD j default).id := by
  intro h
  have h1 := taskIndex_nodup hN hi
  have h2 := taskIndex_nodup hN hj
  rw [h] at h1
  rw [h1] at h2
  exact hij (Prod.mk.inj h2).1

theorem twin {T y : Task} (h : DoneOrSame T y) (l : List Effect) :
    implements y = implements T ∧ stepAt y (firstAttesting y) = stepAt T (firstAttesting T) ∧
      Rejoined y = Rejoined T ∧ (AsksJoin y l ↔ AsksJoin T l) ∧ y.id = T.id := by
  rcases h with rfl | ⟨-, rfl⟩
  · exact ⟨rfl, rfl, rfl, Iff.rfl, rfl⟩
  · exact ⟨rfl, rfl, rfl, Iff.rfl, rfl⟩

/-- The sign-off's move (`acceptedMove`) keeps every task's rows. -/
theorem RowsOf.acceptedMove {id : String} {a b : Stepping} {p : Phase} {t : Task} {n : Nat} (h : RowsOf id a b) :
    RowsOf id a (Workflow.acceptedMove p t n b) := fun q r => by rw [acceptedMove_s]; exact h q r

/-- The sign-off's move (`acceptedMove`) keeps every task's done origin. -/
theorem DoneInv.acceptedMove {st x : Stepping} {p : Phase} {t : Task} {n : Nat} (h : DoneInv st x) :
    DoneInv st (Workflow.acceptedMove p t n x) := fun k hd hn => h k (by rw [← acceptedMove_s p t n x]; exact hd) hn

/-- An effect of a move that is no start stands among its marked effects. -/
theorem mem_acceptedEffects {p : Phase} {t : Task} {n : Nat} {l : List Effect} {f : Effect} (hf : f ∈ l)
    (hk : f.kind ≠ EffectOweTask ∧ f.kind ≠ EffectAwaitAgent) : f ∈ acceptedEffects p t n l := by
  unfold acceptedEffects
  split
  · unfold markAccepted
    rw [← List.take_append_drop n l] at hf
    rcases List.mem_append.mp hf with h | h
    · exact List.mem_append_left _ h
    · refine List.mem_append_right _ (List.mem_map.mpr ⟨f, h, ?_⟩)
      rcases acceptedMark_cases t.id (t.«at» - 1) f with e | ⟨-, hk', -⟩
      · exact e
      · rcases hk' with h' | h'
        · exact absurd h' hk.1
        · exact absurd h' hk.2
  · exact hf

theorem acceptedMove_group (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (p : Phase) (t : Task) {g : GroupTake} (hg : x.group = some g) :
    acceptedMove p t x.effects.length (moveOn x j c n w) = { x with group := some { g with reported := true } } := by
  rw [moveOn_group x j c n w hg, acceptedMove_eq]
  have h : acceptedEffects p t x.effects.length x.effects = x.effects := by
    simpa only [List.append_nil] using acceptedEffects_quiet p t x.effects [] (by simp)
  rw [h]

/-- A move the merge's gate holds emits no start: the gate's tells and reads, then the withdrawals of the wait for
attestation; so the sign-off's mark leaves it. -/
theorem acceptedMove_held (x : Stepping) (j : Nat) (hj : j < x.s.tasks.length) (c : Handoff) (e : Notice)
    (w : StepRecord) (hb : (passAttested x j).1 = true) (hw : (x.s.tasks.getD j default).wait = WaitAttestation)
    (p : Phase) (t : Task) :
    acceptedMove p t x.effects.length (moveOn x j c e w) = moveOn x j c e w := by
  cases hg : x.group
  case some g => rw [acceptedMove_group x j c e w p t hg, moveOn_group x j c e w hg]
  rw [moveOn_held x j c e w hb hw hg]
  obtain ⟨M, ⟨-, -, -, -, -, l1, hl1, hk1⟩, hP, -⟩ := passAttested_held hj hb
  obtain ⟨moots, hm, ⟨-, -, hk2⟩, -⟩ := waitAttestation_withdraws M j
  rw [hP, acceptedMove_eq]
  have he : (waitAttestation M j).effects = x.effects ++ (l1 ++ moots) := by rw [hm, hl1, List.append_assoc]
  have hq : ∀ f ∈ l1 ++ moots, f.kind ≠ EffectOweTask ∧ f.kind ≠ EffectAwaitAgent := by
    intro f hf
    rcases List.mem_append.mp hf with h | h
    · rcases hk1 f h with k | k <;> rw [k] <;> decide
    · rw [(hk2 f h).1]; decide
  rw [he, acceptedEffects_quiet p t _ _ hq, ← he]

private theorem movedStep_for_acceptedMove (st x : Stepping) (j : Nat)
    (ha : st.s.attests = true) (hxA : x.s.attests = true)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hxT : x.s.tasks.getD j default = st.s.tasks.getD j default)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation)
    (hs : (x.s.tasks.getD j default).state ≠ TaskPassed) :
    let T := st.s.tasks.getD j default
    let phase := (stepAt T T.«at»).1.phase
    let row := stepRow st.s T
    let e := moveEnding x.s T phase row (entryRun x.s.runs T.id T.«at» (stepAt T T.«at»).1.role).1
    MovedStep st j x (acceptedMove phase T x.effects.length (moveOn x j (rowHandoff phase row) e.1 e.2)) := by
  let T := st.s.tasks.getD j default
  let phase := (stepAt T T.«at»).1.phase
  let row := stepRow st.s T
  let e := moveEnding x.s T phase row (entryRun x.s.runs T.id T.«at» (stepAt T T.«at»).1.role).1
  let c := rowHandoff phase row
  let out := moveOn x j c e.1 e.2
  let Y := acceptedMove phase T x.effects.length out
  change MovedStep st j x Y
  cases hg : x.group
  case some g =>
    simp only [MovedStep, hg]
    exact acceptedMove_group x j c e.1 e.2 phase T hg
  have hx : x.s.tasks.getD j default = T := hxT
  obtain ⟨hHeld, hPass⟩ := passAttested_waiting x j hj hxA hw hs
  simp only [MovedStep, hg]
  refine ⟨fun gate => ?_, fun hread hopen => ?_⟩
  · have hh : (passAttested x j).1 = false := by
      cases hb : (passAttested x j).1
      · rfl
      · obtain ⟨hr, hn⟩ := hHeld.mp hb
        rw [hx] at hr
        exact (gate.elim (fun h => h hr) (fun h => hn h)).elim
    have hpf := passAttested_passedFrom x j hxA hw hh
    obtain ⟨hAF, -, -⟩ := passAttested_through hj hh
    have hmove := moveOn_moves x j c e.1 e.2 (s := st.s)
      ((passAttested_attests x j).trans (hxA.trans ha.symm)) hj hN hh
    simp only [hg, Option.isSome_none, Bool.false_eq_true, ↓reduceIte] at hmove
    rw [hpf] at hAF hmove
    have hyAt : Y.«at» = x.«at» := by
      dsimp only [Y, out]
      rw [acceptedMove_at, moveOn_at_through hh hg, hpf, passedFrom_at]
    have hyState : Y.s = out.s := acceptedMove_s _ _ _ _
    have hgY := congrArg Stepping.group (acceptedMove_eq phase T x.effects.length out)
    have hcY := congrArg Stepping.carry (acceptedMove_eq phase T x.effects.length out)
    refine ⟨hAF, by rw [← hpf, hPass hh, hx], hyAt, out.effects,
      movesFrom_congr hmove hyState.symm rfl, acceptedMove_effects _ _ _ _, hgY, hcY⟩
  · have hb : (passAttested x j).1 = true := hHeld.mpr ⟨by rw [hx]; exact hread, hopen⟩
    have hy : Y = out := acceptedMove_held x j hj c e.1 e.2 hb hw phase T
    rcases moveOn_ends x j c e.1 e.2 hj hw hg with ⟨-, hwait, -, hstate⟩ | ⟨hfalse, -⟩
    · rw [hy]
      refine ⟨?_, hwait, hstate hs, ?_⟩
      · dsimp only [out]
        rw [moveOn_held x j c e.1 e.2 hb hw hg]
        obtain ⟨M, hF, hP, -⟩ := passAttested_held hj hb
        exact ⟨M, hF, hP⟩
      · dsimp only [out]
        rw [moveOn_held x j c e.1 e.2 hb hw hg]
        exact held_writes x j hw hb
    · rw [hb] at hfalse
      exact Bool.noConfusion hfalse

set_option maxHeartbeats 1000000 in
theorem settle_loop (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) : LoopQ st (finishAttested st).s.tasks.length (settlePass st) := by
  have hW := whole_finishAttested st
  obtain ⟨hRows, hView⟩ := finishAttested_rows_view st
  have hids : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
  have hlen : (finishAttested st).s.tasks.length = st.s.tasks.length := length_of_ids hids
  have h0 : LoopQ st 0 (finishAttested st) := by
    refine ⟨?_, fun _ _ => rfl, fun k _ _ => RowsOf.of_eq hRows, fun k hk => absurd hk (Nat.not_lt_zero _), rfl,
      fun k hk => absurd hk (Nat.not_lt_zero _), DoneInv.start st⟩
    obtain ⟨⟨ha', hm, hid, l, hl⟩, hd⟩ := hW
    refine ⟨⟨ha', hm, hid, l, hl, fun j => ?_⟩, fun k _ => DoneOrSame.refl _⟩
    rcases hd j with h | ⟨hp, h⟩
    · exact Or.inl h
    · exact Or.inr (Or.inl ⟨hp, h⟩)
  rw [settlePass_eq]
  simp only [ha, hlin, Bool.not_true, Bool.or_false, Bool.false_eq_true, ↓reduceIte]
  refine forIn_pos (P := LoopQ st) _ _ _ h0 ?_
  intro n hn x hQ
  suffices H : ∀ y, settleBody (finishAttested st).s ((finishAttested st).s.tasks.getD n default) x =
      ForInStep.yield y → y = settleAt st (n + 1) → LoopQ st (n + 1) y by
    refine ⟨_, settleBody_yield _ _ _, H _ (settleBody_yield _ _ _) ?_⟩
    rw [settleAt_succ st hn, ← hQ.2.2.2.2.1]
  intro y hy hyAt
  have hXat : x = settleAt st n := hQ.2.2.2.2.1
  have hxl : n < x.s.tasks.length := by rw [length_of_ids hQ.1.1.2.2.1, ← hlen]; exact hn
  have hxN : (x.s.tasks.map (·.id)).Nodup := by rw [hQ.1.1.2.2.1]; exact hN
  have hnst : n < st.s.tasks.length := by rw [← hlen]; exact hn
  have hti : taskIndex x.s.tasks ((finishAttested st).s.tasks.getD n default).id = (n, true) := by
    rw [← getD_id (hQ.1.1.2.2.1.trans hids.symm) n]
    exact taskIndex_nodup hxN hxl
  unfold settleBody at hy
  dsimp only [Id.run, pure, bind] at hy
  rw [hti] at hy
  dsimp only at hy
  rw [joinInputs_view hView, joinedCurrent_view hView, finishAttested_runs] at hy
  have hTU : DoneOrSame (st.s.tasks.getD n default) ((finishAttested st).s.tasks.getD n default) := hW.2 n
  have hUx : DoneOrSame ((finishAttested st).s.tasks.getD n default) (x.s.tasks.getD n default) :=
    hQ.1.2 n (Nat.le_refl n)
  have hRx : RowsOf (st.s.tasks.getD n default).id st x := hQ.2.2.1 n (Nat.le_refl n) hnst
  have hkeep : joinedCurrent st.s.tasks (st.s.tasks.getD n default) = false →
      (finishAttested st).s.tasks.getD n default = st.s.tasks.getD n default := finishAttested_keeps st hnst
  have hRk : ∀ k, n + 1 ≤ k → k < st.s.tasks.length → (x.s.tasks.getD n default).id ≠ (st.s.tasks.getD k default).id :=
    fun k hk hkl => by
      rw [(twin (hTU.trans hUx) []).2.2.2.2]
      exact ids_ne hN hnst hkl (by omega)
  generalize hU : (finishAttested st).s.tasks.getD n default = U at hTU hUx hkeep hy
  have hGood : ∀ y, (Rejoins st.s (st.s.tasks.getD n default) →
      (stepAt (st.s.tasks.getD n default) (firstAttesting (st.s.tasks.getD n default))).2 = true →
      ((aTaskVerifies (settleAt st n).s.tasks = false →
        y.s.tasks.getD n default = Rejoined (st.s.tasks.getD n default) ∧
          ∃ l, y.effects = st.effects ++ l ∧ AsksJoin (st.s.tasks.getD n default) l) ∧
        (aTaskVerifies (settleAt st n).s.tasks = true →
          DoneOrSame (verifyingHeld (st.s.tasks.getD n default)) (y.s.tasks.getD n default)))) →
      (MovesOn st.s (st.s.tasks.getD n default) →
        if (settleAt st n).group.isSome then
          DoneOrSame ((settleAt st n).s.tasks.getD n default) (y.s.tasks.getD n default)
        else
          ((¬ GateRead (st.s.tasks.getD n default) ∨ GateOpensAt (settleAt st n) n) →
            (∃ l, y.effects = st.effects ++ l ∧ EndsStep st.s (st.s.tasks.getD n default) l) ∧
            MovedOn st n (y.s.tasks.getD n default) y.effects) ∧
          (GateRead (st.s.tasks.getD n default) → ¬ GateOpensAt (settleAt st n) n →
            (y.s.tasks.getD n default).wait = WaitAttestation ∧ (y.s.tasks.getD n default).state ≠ TaskPassed)) →
      Good st n y := fun y h1 h2 => ⟨h1, h2⟩
  have hStep : ∀ y, (Rejoins st.s (st.s.tasks.getD n default) →
      ((stepAt (st.s.tasks.getD n default) (firstAttesting (st.s.tasks.getD n default))).2 = true →
        y = rejoinedFrom x n (decide (RejoinsUnjoined st.s (st.s.tasks.getD n default)))) ∧
      ((stepAt (st.s.tasks.getD n default) (firstAttesting (st.s.tasks.getD n default))).2 = false → y = x)) →
      (MovesOn st.s (st.s.tasks.getD n default) → MovedStep st n x y) →
      (¬ Rejoins st.s (st.s.tasks.getD n default) →
        ¬ MovesOn st.s (st.s.tasks.getD n default) → y = x) →
      SettleStep st n x y := fun y h1 h2 h3 => ⟨h1, h2, h3⟩
  generalize hT : st.s.tasks.getD n default = T at hTU hkeep hRx hGood hStep
  have hInv := hQ.1
  obtain ⟨mx, hmx, -⟩ := hQ.1.1.2.2.2
  have asks : ∀ {l : List Effect}, AsksJoin T l → AsksJoin T (mx ++ l) := fun ⟨f, hf, h⟩ =>
    ⟨f, List.mem_append_right _ hf, h⟩
  have idleNo : RejoinsIdle st.s T → T.state = TaskRunning → T.wait = WaitAttestation → False := fun c hr hw => by
    rcases c.2.2.2.1 with hp | ⟨-, hw', -⟩
    · rw [hr] at hp; exact absurd hp (by decide)
    · rw [hw] at hw'; exact absurd hw' (by decide)
  have hSx : ∀ k, DoneOrSame (st.s.tasks.getD k default) ((finishAttested st).s.tasks.getD k default) := hW.2
  have hrun : T.state = TaskRunning → U = T := fun h => hTU.of_ne (by rw [h]; exact running_ne_passed')
  have hidle : RejoinsIdle st.s T → U = T := fun h => by
    rcases h.2.2.2.1 with hp | ⟨hr, -⟩
    · exact hkeep h.2.2.1
    · exact hrun hr
  have hwaits : WaitsSettled st.s T → U = T := fun h => hrun h.1
  split at hy
  · rename_i hc1
    injection hy with hy
    subst hy
    have hd : U.state ≠ TaskDone := by
      intro h
      have h1 : (TaskDone == TaskPassed) = false := by decide
      have h2 : (TaskDone == TaskRunning) = false := by decide
      simp [h, h1, h2] at hc1
    have hUT1 : U = T := by
      rcases hTU with h | ⟨-, h⟩
      · exact h
      · rw [h] at hd; exact absurd rfl hd
    have hRI : RejoinsIdle st.s T := idle_of_c1 (by rw [← hUT1]; exact hc1)
    have hxT : DoneOrSame T (x.s.tasks.getD n default) := by rw [← hUT1]; exact hUx
    obtain ⟨hF, -⟩ := rejoin_frame x n
    refine hQ.step (rejoin_step hQ.1 (fun _ _ _ _ => hSx n)) hF (fun k hk hkl => rowsOf_rejoin x n (hRk k hk hkl))
      (by rw [hU]; exact hd)
      (hGood _ (fun c hok => ⟨fun hv => ?_, fun hv => ?_⟩) (fun c => ?_)) hyAt
      (hStep _ (fun _ => ⟨fun hok => ?_, fun hok => ?_⟩) (fun c => ?_) (fun hn _ => absurd (Or.inl hRI) hn))
      (DoneInv.rejoin hQ.2.2.2.2.2.2 hxl ((twin hxT []).1.trans hRI.1))
    · rcases c with c | c | c
      · have hUT := hidle c
        subst hUT
        have hx := twin hUx
        obtain ⟨hi, hs, hr, -, -⟩ := hx []
        obtain ⟨h1, l, hl, hj⟩ := rejoin_exact x n hxl (by rw [hi]; exact c.1) (by rw [hs]; exact hok)
          (by rw [hXat]; exact hv)
        exact ⟨by rw [h1, hr], mx ++ l, by rw [hl, hmx, List.append_assoc], asks (((hx l).2.2.2.1).mp hj)⟩
      · exfalso
        have hUT := hwaits c.2.1
        subst hUT
        rw [waiting_c1 c.2.1.1 c.2.1.2.1] at hc1
        exact Bool.false_ne_true hc1
      · exfalso
        have hUT := hrun c.2.2.1
        subst hUT
        rw [waiting_c1 c.2.2.1 c.2.2.2.1] at hc1
        exact Bool.false_ne_true hc1
    · have hi : implements (x.s.tasks.getD n default) = false := (twin hxT []).1.trans hRI.1
      have hok' : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true := by
        rw [(twin hxT []).2.1]; exact hok
      rw [rejoin_verifying x n hi hok' (by rw [hXat]; exact hv), waitVerifying_getD_self x n hxl]
      exact hxT.held
    · exfalso
      have hUT := hwaits c.1
      subst hUT
      rw [waiting_c1 c.1.1 c.1.2.1] at hc1
      exact Bool.false_ne_true hc1
    · rw [decide_eq_false (fun hu => (unjoined_not hu).1 hRI)]
      exact rejoin_full x n ((twin hxT []).1.trans hRI.1) (by rw [(twin hxT []).2.1]; exact hok)
    · exact rejoin_noop x n (by rw [(twin hxT []).2.1]; exact hok)
    · exfalso
      have hUT := hwaits c.1
      subst hUT
      rw [waiting_c1 c.1.1 c.1.2.1] at hc1
      exact Bool.false_ne_true hc1
  · rename_i hc1
    split at hy
    · rename_i hg
      injection hy with hy
      subst hy
      have hRno : ¬ Rejoins st.s T := by
        rintro (c | c | c)
        · have hUT := hidle c
          subst hUT
          exact hc1 (idle_c1 c)
        · have hUT := hwaits c.2.1
          subst hUT
          rw [settled_guard c.2.1] at hg
          exact Bool.false_ne_true hg
        · have hUT := hrun c.2.2.1
          subst hUT
          rw [unjoined_guard c] at hg
          exact Bool.false_ne_true hg
      have hMno : ¬ MovesOn st.s T := by
        intro c
        have hUT := hwaits c.1
        subst hUT
        rw [settled_guard c.1] at hg
        exact Bool.false_ne_true hg
      exact hQ.skip (hGood _ (fun c _ => absurd c hRno) (fun c => absurd c hMno)) hyAt
        (hStep _ (fun c => absurd c hRno) (fun c => absurd c hMno) (fun _ _ => rfl))
    · rename_i hg
      obtain ⟨hr, hw⟩ := guard_bools hg
      have hUT : U = T := by
        rcases hTU with h | ⟨-, h⟩
        · exact h
        · rw [h] at hr; exact absurd hr (by show TaskDone ≠ TaskRunning; decide)
      rw [hUT] at hr hw hUx hy
      obtain ⟨-, -, hj, ho⟩ := guard_parts (s := st.s) (T := T) (by rw [← hUT]; exact Bool.eq_false_iff.mpr hg)
      have hxU := hUx.of_ne (by rw [hr]; exact running_ne_passed')
      have hrow : rowAt x.s.rows T.id T.«at» (stepAt T T.«at»).1.role = stepRow st.s T :=
        rowAt_of hRx _ _
      rw [hrow] at hy
      have hdn : ((finishAttested st).s.tasks.getD n default).state ≠ TaskDone := by
        rw [hU, hUT, hr]; decide
      -- While a task of the stepping at its turn verifies, the rejoin of this waiting task, carried or not, holds it
      -- for that verifying.
      have held : ∀ c, implements T = false → (stepAt T (firstAttesting T)).2 = true →
          aTaskVerifies (settleAt st n).s.tasks = true →
          DoneOrSame (verifyingHeld T) ((rejoinAttester x n c).s.tasks.getD n default) := by
        intro c hi hok hv
        rw [rejoin_verifying x n (by rw [hxU]; exact hi) (by rw [hxU]; exact hok) (by rw [hXat]; exact hv),
          waitVerifying_getD_self x n hxl, hxU]
        exact DoneOrSame.refl _
      split at hy
      · rename_i hr1
        split at hy
        · -- LEGION 2026-12-19 11:30:16Z: a task waiting for attestation before its first join is rejoined.
          rename_i hu
          injection hy with hy
          subst hy
          have hRU : RejoinsUnjoined st.s T := unjoined_of hr hw hj ho hr1 hu
          obtain ⟨-, -, hMno⟩ := unjoined_not hRU
          obtain ⟨hF, -⟩ := rejoin_frame x n true
          refine hQ.step (rejoin_step hQ.1 (fun _ _ _ _ => hSx n)) hF
            (fun k hk hkl => rowsOf_rejoin x n (hRk k hk hkl)) hdn
            (hGood _ (fun _ hok => ⟨fun hv => ?_, fun hv => ?_⟩) (fun c => absurd c hMno)) hyAt
            (hStep _ (fun _ => ⟨fun hok => ?_, fun hok => ?_⟩) (fun c => absurd c hMno)
              (fun hn _ => absurd (Rejoins.unjoined hRU) hn))
            (DoneInv.rejoin hQ.2.2.2.2.2.2 hxl (by rw [hxU]; exact hRU.1))
          · obtain ⟨h1, l, hl, hj⟩ :=
              rejoin_exact x n hxl (by rw [hxU]; exact hRU.1) (by rw [hxU]; exact hok) (by rw [hXat]; exact hv) true
            rw [hxU] at h1 hj
            exact ⟨h1, mx ++ l, by rw [hl, hmx, List.append_assoc], asks hj⟩
          · exact held _ hRU.1 hok hv
          · rw [decide_eq_true hRU]
            exact rejoin_full x n (by rw [hxU]; exact hRU.1) (by rw [hxU]; exact hok)
          · exact rejoin_noop x n (by rw [hxU]; exact hok)
        · rename_i hu
          injection hy with hy
          subst hy
          have hRno : ¬ Rejoins st.s T := by
            rintro (c | c | c)
            · exact idleNo c hr hw
            · rw [stands_r1 c.2.1.2.2.2.2] at hr1; exact Bool.false_ne_true hr1
            · exact hu (unjoined_u c)
          have hMno : ¬ MovesOn st.s T := fun c => by
            rw [stands_r1 c.1.2.2.2.2] at hr1; exact Bool.false_ne_true hr1
          exact hQ.skip (hGood _ (fun c _ => absurd c hRno) (fun c => absurd c hMno)) hyAt
            (hStep _ (fun c => absurd c hRno) (fun c => absurd c hMno) (fun _ _ => rfl))
      · rename_i hr1
        split at hy
        · rename_i hr2
          injection hy with hy
          subst hy
          have hRW : RejoinsWaiting st.s T :=
            waiting_of_r2 ⟨hr, hw, hj, ho, stands_of_r1 (Bool.eq_false_iff.mpr hr1)⟩ hr2
          obtain ⟨hF, -⟩ := rejoin_frame x n
          refine hQ.step (rejoin_step hQ.1 (fun _ _ _ _ => hSx n)) hF
            (fun k hk hkl => rowsOf_rejoin x n (hRk k hk hkl)) hdn
            (hGood _ (fun c hok => ⟨fun hv => ?_, fun hv => ?_⟩) (fun c => ?_)) hyAt
            (hStep _ (fun _ => ⟨fun hok => ?_, fun hok => ?_⟩) (fun c => ?_) (fun hn _ => absurd (Rejoins.waiting hRW) hn))
            (DoneInv.rejoin hQ.2.2.2.2.2.2 hxl (by rw [hxU]; exact hRW.1))
          · rcases c with c | c | c
            · exact absurd (idleNo c hr hw) id
            · obtain ⟨h1, l, hl, hj⟩ := rejoin_exact x n hxl (by rw [hxU]; exact c.1) (by rw [hxU]; exact hok)
                (by rw [hXat]; exact hv)
              rw [hxU] at h1 hj
              exact ⟨h1, mx ++ l, by rw [hl, hmx, List.append_assoc], asks hj⟩
            · exact absurd (unjoined_r1 c) hr1
          · exact held _ hRW.1 hok hv
          · exfalso
            rw [moves_r2 c] at hr2; exact Bool.false_ne_true hr2
          · rw [decide_eq_false (fun hu => (unjoined_not hu).2.1 hRW)]
            exact rejoin_full x n (by rw [hxU]; exact hRW.1) (by rw [hxU]; exact hok)
          · exact rejoin_noop x n (by rw [hxU]; exact hok)
          · exfalso
            rw [moves_r2 c] at hr2; exact Bool.false_ne_true hr2
        · rename_i hr2
          split at hy
          · rename_i hr3
            injection hy with hy
            subst hy
            have hRno : ¬ Rejoins st.s T := by
              rintro (c | c | c)
              · exact idleNo c hr hw
              · exact hr2 (waiting_r2 c)
              · exact hr1 (unjoined_r1 c)
            have hMno : ¬ MovesOn st.s T := fun c => by
              rw [moves_r3 c] at hr3; exact Bool.false_ne_true hr3
            exact hQ.skip (hGood _ (fun c _ => absurd c hRno) (fun c => absurd c hMno)) hyAt
              (hStep _ (fun c => absurd c hRno) (fun c => absurd c hMno) (fun _ _ => rfl))
          · rename_i hr3
            injection hy with hy
            subst hy
            have hxa : x.s.attests = true := by rw [hXat, settleAt_attests]; exact ha
            have hsx : (x.s.tasks.getD n default).state ≠ TaskPassed := by rw [hxU, hr]; exact running_ne_passed'
            have hwx : (x.s.tasks.getD n default).wait = WaitAttestation := by rw [hxU]; exact hw
            obtain ⟨hHeld, hPass⟩ := passAttested_waiting x n hxl hxa hwx hsx
            obtain ⟨hF, -⟩ := moveOn_frame x n _ _ _ hxl hxN
            have hmv : MovesOn st.s T := moves_of_r2
              ⟨hr, hw, hj, ho, stands_of_r1 (Bool.eq_false_iff.mpr hr1)⟩ (lets_of_r3 (Bool.eq_false_iff.mpr hr3))
              (Bool.eq_false_iff.mpr hr2)
            have groupCase (A B : Prop) (serial : x.group = none → B)
                (member : ∀ g, x.group = some g → A) :
                if (settleAt st n).group.isSome then A else B := by
              rw [← congrArg Stepping.group hXat]
              cases hg : x.group
              · exact serial hg
              · exact member _ hg
            have hlx : st.effects.length ≤ x.effects.length := hQ.1.len
            refine hQ.step ((move_step hQ.1 hSx hxl hxN (by rw [hU, hUT]; exact hr) (by rw [hU, hUT]; exact hw) _ _ _
                (by rw [hU, hUT]; exact (moveEnding_task _ _ _ _ _))).acceptedMove hlx _ _)
              (hF.acceptedMove (Nat.le_refl _) _ _)
              (fun k hk hkl => (rowsOf_moveOn x n _ _ _ hxl hxN (hRk k hk hkl)).acceptedMove) hdn
              (hGood _ (fun c _ => ?_)
                (fun _ => groupCase _ _ (fun hxg => ⟨fun g => ?_, fun g1 g2 => ?_⟩) (fun _ hxg => ?_))) hyAt
              (hStep _ (fun c => ?_) (fun _ => ?_) (fun _ hm => absurd hmv hm))
              (DoneInv.move hQ.2.2.2.2.2.2 hXat (hxU.trans hT.symm) (by rw [hT]; exact hmv) hnst hxl hxN _ _ _
                ).acceptedMove
            · exfalso
              rcases c with c | c | c
              · exact idleNo c hr hw
              · exact hr2 (waiting_r2 c)
              · exact hr1 (unjoined_r1 c)
            · have hh : (passAttested x n).1 = false := by
                cases hb : (passAttested x n).1
                · rfl
                · obtain ⟨gr, ng⟩ := hHeld.mp hb
                  rw [hxU] at gr
                  rw [← hXat] at g
                  rcases g with g | g
                  · exact absurd gr g
                  · exact absurd g ng
              rcases moveOn_ends x n _ _ _ hxl hwx hxg with ⟨hb, -⟩ | ⟨-, l, hl, f, hf, hk, hs⟩
              · rw [hh] at hb; exact absurd hb Bool.false_ne_true
              · have hfk : f.kind ≠ EffectOweTask ∧ f.kind ≠ EffectAwaitAgent := by rw [hk]; decide
                refine ⟨⟨mx ++ acceptedEffects (stepAt T T.«at»).1.phase T 0 l,
                  by rw [acceptedMove_effects, hl, acceptedEffects_append, hmx, List.append_assoc], f,
                  List.mem_append_right _ (mem_acceptedEffects hf hfk), hk, ?_⟩, ?_⟩
                · obtain ⟨e1, e2, e3, e4, e5⟩ := endingOf_fields x.s T (stepAt T T.«at»).1.phase (stepRow st.s T)
                    (entryRun x.s.runs T.id T.«at» (stepAt T T.«at»).1.role).1
                  rw [hs, moveEnding_snd, workedEnd_ending]
                  exact ⟨e1, e2, e3, e4, e5, rfl⟩
                · unfold MovedOn
                  dsimp only [rowHandoff]
                  rw [← hXat, hT]
                  have hpf := passAttested_passedFrom x n hxa hwx hh
                  obtain ⟨hAF, -, -⟩ := passAttested_through hxl hh
                  have hmv := moveOn_moves x n (rowHandoff (stepAt T T.«at»).1.phase (stepRow st.s T))
                    (moveEnding x.s T (stepAt T T.«at»).1.phase (stepRow st.s T)
                      (entryRun x.s.runs T.id T.«at» (stepAt T T.«at»).1.role).1).1
                    (moveEnding x.s T (stepAt T T.«at»).1.phase (stepRow st.s T)
                      (entryRun x.s.runs T.id T.«at» (stepAt T T.«at»).1.role).1).2 (s := st.s)
                    ((passAttested_attests x n).trans (hxa.trans ha.symm)) hxl hxN hh
                  simp only [rowHandoff, hxg, Option.isSome_none, Bool.false_eq_true, ↓reduceIte] at hmv
                  rw [hpf] at hAF hmv
                  refine ⟨_, _, hxU, hAF, ?_, hmv, ⟨[], ?_⟩, Or.inl ?_⟩
                  · rw [← hpf, hPass hh, hxU]
                  · rw [List.append_nil, acceptedMove_effects]; congr 3; simp only [bne_iff_ne, ne_eq, ite_not]
                  · rw [acceptedMove_s]; congr 4; simp only [bne_iff_ne, ne_eq, ite_not]
            · have hb : (passAttested x n).1 = true := hHeld.mpr ⟨by rw [hxU]; exact g1, by rw [hXat]; exact g2⟩
              rcases moveOn_ends x n _ _ _ hxl hwx hxg with ⟨-, h1, -, h3⟩ | ⟨hb', -⟩
              · rw [acceptedMove_s]; exact ⟨h1, h3 hsx⟩
              · rw [hb] at hb'; exact Bool.noConfusion hb'
            · rw [← hXat, acceptedMove_group x n _ _ _ _ _ hxg]
              exact DoneOrSame.refl _
            · exfalso
              rcases c with c | c | c
              · exact idleNo c hr hw
              · exact hr2 (waiting_r2 c)
              · exact hr1 (unjoined_r1 c)
            · have hm := movedStep_for_acceptedMove st x n ha hxa hxl hxN (hxU.trans hT.symm) hwx hsx
              simpa only [hT, rowHandoff, bne_iff_ne, ne_eq, ite_not] using hm

/-! ## The ancestry read the rounds ask -/

theorem AsksRead.grow {s : State} {t : Task} {a b : Stepping} (h : AsksRead s t a.effects) (hg : Grows a b) :
    AsksRead s t b.effects := by
  obtain ⟨f, hf, h1, h2⟩ := h
  obtain ⟨m, hm⟩ := hg
  exact ⟨f, by rw [hm]; exact List.mem_append_left _ hf, h1, h2⟩

theorem grows_queue (x : Stepping) (s : State) (T : Task) : Grows x (queueAttestationRead x s T) := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals first | exact Grows.refl _ | exact grows_emit _ _

theorem queue_reads (x : Stepping) (s : State) (T : Task) (h : ReadDue s T) :
    AsksRead s T (queueAttestationRead x s T).effects := by
  obtain ⟨h1, h2, h3⟩ := h
  have hc : (!inputsDone s.tasks T || readStands s T) = false := by
    simp only [h1, h2, Bool.not_true, Bool.or_self]
  unfold queueAttestationRead
  simp only [hc, Bool.false_eq_true, ↓reduceIte]
  generalize hr : latestRunAt s.runs T.id T.«at» = p at h3
  obtain ⟨run, ok⟩ := p
  dsimp only at h3 ⊢
  subst h3
  simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  have hread : ({ task := T.id, attempt := T.joinAttempt, position := T.«at», entry := run.entry } : ReadInputs) =
      readOf s T := by unfold readOf; rw [hr]
  split
  · rename_i ha
    obtain ⟨f, hf, hfk⟩ := List.any_eq_true.mp ha
    simp only [Bool.and_eq_true, beq_iff_eq] at hfk
    exact ⟨f, hf, hfk.1, hfk.2.trans hread⟩
  · exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl, hread⟩

/-- The first round asks the ancestry read of each passed task whose read is due in the settle's input. -/
theorem finishPass_reads (st : Stepping) :
    ∀ k, k < st.s.tasks.length → (st.s.tasks.getD k default).state = TaskPassed →
      ReadDue st.s (st.s.tasks.getD k default) →
      AsksRead st.s (st.s.tasks.getD k default) (finishPass st).effects := by
  let P := fun n (p : Stepping × Nat) => p.2 = n ∧
    ∀ k, k < n → (st.s.tasks.getD k default).state = TaskPassed → ReadDue st.s (st.s.tasks.getD k default) →
      AsksRead st.s (st.s.tasks.getD k default) p.1.effects
  unfold finishPass
  intro k hk
  refine (forIn_pos (P := P) _ _ _ ⟨rfl, fun k hk => absurd hk (Nat.not_lt_zero _)⟩ ?_).2 k hk
  rintro n hn ⟨x, i⟩ ⟨hi, hpre⟩
  dsimp only at hi hpre ⊢
  subst hi
  split
  · rename_i hnp
    refine ⟨_, rfl, rfl, fun k hk hp hd => ?_⟩
    by_cases hki : k = i
    · subst hki; exact absurd hp (by simpa using hnp)
    · exact hpre k (by omega) hp hd
  · have hg := grows_queue x st.s (st.s.tasks.getD i default)
    split
    · refine ⟨_, rfl, rfl, fun k hk hp hd => ?_⟩
      by_cases hki : k = i
      · subst hki; exact queue_reads _ _ _ hd
      · exact (hpre k (by omega) hp hd).grow hg
    · refine ⟨_, rfl, rfl, fun k hk hp hd => ?_⟩
      by_cases hki : k = i
      · subst hki; exact queue_reads _ _ _ hd
      · exact (hpre k (by omega) hp hd).grow hg

theorem grows_clearRejoinedRound (a : Stepping) (t : Task) (place : Int64) (step : LineStep) :
    Grows a (clearRejoinedRound a t place step) := by
  obtain ⟨rows, linked, h⟩ := clearRejoinedRound_frame a t place step
  rw [h]
  exact grows_of_eq rfl

theorem grows_rejoin (x : Stepping) (n : Nat) {c : Bool} : Grows x (rejoinAttester x n c) := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · exact Grows.refl _
  split
  · rcases waitVerifying_cases x n with h | ⟨-, h⟩ <;> rw [h]
    · exact Grows.refl _
    · exact grows_of_eq rfl
  · let T := x.s.tasks.getD n default
    let q := mootOwed x (fun o => o.task == T.id) Core.EntrySuperseded
    let u : Task := { T with
      «at» := firstAttesting T, state := TaskRunning, wait := WaitJoin, pass := T.pass + 1,
      joinAttempt := T.joinAttempt + 1 }
    let next : Stepping := { q with
      s.tasks := putTask q.s.tasks n u,
      s.runningAgents := (forgetRunningAgent q T.id).s.runningAgents }
    have h : Grows x next := (grows_mootOwed x _ _).trans (grows_of_eq rfl)
    exact (h.trans (grows_clearRejoinedRound _ _ _ _)).trans (grows_emit _ _)

theorem settleBody_grows (settled : State) (t : Task) (x : Stepping) :
    ∀ y, settleBody settled t x = ForInStep.yield y → Grows x y := by
  intro y hy
  unfold settleBody at hy
  dsimp only [Id.run, pure, bind] at hy
  repeat' split at hy
  all_goals (injection hy with hy; subst hy)
  all_goals first
    | exact Grows.refl _
    | exact grows_rejoin _ _
    | (obtain ⟨m, hm, -⟩ := waits_moveOn 0 x _ _ _ _; exact ⟨m, hm⟩)
    | (obtain ⟨m, hm, -⟩ := (keeps_moveOn 0 x _ _ _ _).acceptedMove _ _; exact ⟨m, hm⟩)

theorem grows_settleAt (st : Stepping) (j : Nat) : Grows (finishAttested st) (settleAt st j) := by
  unfold settleAt
  suffices ∀ (l : List Task) (x : Stepping), Grows (finishAttested st) x →
      Grows (finishAttested st) (l.foldl (fun x t => settleStep (finishAttested st).s t x) x) from
    this _ _ (Grows.refl _)
  intro l
  induction l with
  | nil => intro x h; exact h
  | cons t l ih => intro x h; exact ih _ (h.trans (settleBody_grows _ _ _ _ (settleBody_yield _ _ _)))

theorem grows_finish (st : Stepping) : Grows (finishPass st) (finishAttested st) := by
  unfold finishAttested finishRounds
  dsimp only
  split
  · exact Grows.refl _
  · exact grows_of_frame (finishRounds_frame _ _)

/-- The settle asks the ancestry read of each passed task whose read is due in its input. -/
theorem settle_reads (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∀ j, j < st.s.tasks.length → (st.s.tasks.getD j default).state = TaskPassed →
      ReadDue st.s (st.s.tasks.getD j default) →
      AsksRead st.s (st.s.tasks.getD j default) (settlePass st).effects := by
  intro j hj hp hd
  have hL := settle_loop st hN ha hlin
  rw [hL.2.2.2.2.1]
  exact (finishPass_reads st j hj hp hd).grow ((grows_finish st).trans (grows_settleAt st _))

/-- In one pass of doc.go's "To settle the attestations", task `T` at index `j` of the input `st` becomes `outT`
and the pass adds effects `m`. A passed task whose attestation is complete becomes done. An attester that
implements nothing is rejoined at its first attesting place, running, with Pass and JoinAttempt raised, under
`RejoinsIdle`, `RejoinsWaiting` or `RejoinsUnjoined`. Otherwise a waiting task whose work stands can move on,
subject to the merge gate. It goes back only where no task of the stepping its step begins with (`settleAt st j`)
verifies (`aTaskVerifies`): nothing re-attests while a task verifies (LEGION's rule).

doc.go lines 562-569 read the gate on the issue at `T`'s move, after the moves the settle made before it: the stepping
`settleAt st j`. Where the gate is not read (`GateRead`), or is read and opens there (`GateOpensAt`), `T` moves on
(`MovedOn`: its pass recorded, it leaves its place as lines 551-557 say, carrying its row's report) and its step
ends with its row's claim and record; where the gate is read and shut there, `T` still waits for attestation, not
passed.

The fifth clause is the making done read whole: the rounds of lines 651-652 repeated until a round makes none
(`finishedTasks`), a task one of them makes done is that done task at the end. The sixth is the ask of lines 320-322
and 569-570: a passed task whose ancestry read is due has that read asked in the step. The last bounds the making
done: a task done at the end and not in the input was made done where its attestation was complete by the rounds'
reading, by its own move, or by the rounds the merge's gate runs at another task's move (`DoneOrigin`).

"A step's work stands" is doc.go:653's rule (`WorkStandsDoc`), which the copy follows since LEGION's `81211bb4`;
`Witnesses/WorkStandsGap.lean` records the old guard. -/
def AttestRule (st : Stepping) (j : Nat) (outT : Task) (m : List Effect) : Prop :=
  let s := st.s
  let T := st.s.tasks.getD j default
  (T.state = TaskPassed → AttestationComplete s T → outT = { T with state := TaskDone, wait := "" }) ∧
  (Rejoins s T → (stepAt T (firstAttesting T)).2 = true →
    (aTaskVerifies (settleAt st j).s.tasks = false → outT = Rejoined T ∧ AsksJoin T m) ∧
    (aTaskVerifies (settleAt st j).s.tasks = true → DoneOrSame (verifyingHeld T) outT)) ∧
  (MovesOn s T → (¬ GateRead T ∨ GateOpensAt (settleAt st j) j) →
    if (settleAt st j).group.isSome then DoneOrSame ((settleAt st j).s.tasks.getD j default) outT
    else EndsStep s T m ∧ MovedOn st j outT (st.effects ++ m)) ∧
  (MovesOn s T → GateRead T → ¬ GateOpensAt (settleAt st j) j →
    if (settleAt st j).group.isSome then DoneOrSame ((settleAt st j).s.tasks.getD j default) outT
    else outT.wait = WaitAttestation ∧ outT.state ≠ TaskPassed) ∧
  (((finishedTasks s).getD j default).state = TaskDone → outT = (finishedTasks s).getD j default) ∧
  (T.state = TaskPassed → ReadDue s T → AsksRead s T (st.effects ++ m)) ∧
  (outT.state = TaskDone → T.state ≠ TaskDone → DoneOrigin st j)

/-- One pass of the settle of the attestations from `st` to `A` as a chain of steppings: it starts from the input after
the rounds of doc.go lines 651-652, whole (`RoundsWrite`: the tasks they leave, their tells and reads, nothing else; so
the rest kept but for told messages and effect ids, `Keeps3` and `AttestFrame`); each task of that list, in order, is
settled by its step (`SettleStep`); and it ends at `A`. Each part is whole, so the chain fixes `A`
(`chain_determines`). -/
def SettleChain (st A : Stepping) : Prop :=
  ∃ X : Nat → Stepping, Keeps3 st.s (X 0).s ∧ AttestFrame st (X 0) ∧ (X 0).s.tasks = finishedTasks st.s ∧
    X (finishedTasks st.s).length = A ∧
    (∀ k, k < (finishedTasks st.s).length → SettleStep st k (X k) (X (k + 1))) ∧ RoundsWrite st (X 0)

/-- The copy's pass of the settle of the attestations (`settlePass`) is such a chain. -/
theorem settle_chain (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) : SettleChain st (settlePass st) := by
  have hL := settle_loop st hN ha hlin
  rw [finishAttested_tasks] at hL
  refine ⟨settleAt st, ?_, finishAttested_frame st, ?_, hL.2.2.2.2.1.symm, hL.2.2.2.2.2.1,
    roundsWrite_finishAttested st⟩
  · exact finishRounds_inv (fun x => Keeps3 st.s x.s) (fun x hx => hx.trans (keeps3_finishPass x)) _ _
      (Keeps3.refl _)
  · exact finishAttested_tasks st

/-- Where no task of the input rejoins or moves on by the rule, a chain of the pass's steps leaves every task as the
rounds left it, and emits only the rounds' tells and reads. -/
theorem chain_left {st A : Stepping} (hC : SettleChain st A)
    (hL : ∀ k, k < (finishedTasks st.s).length →
      ¬ Rejoins st.s (st.s.tasks.getD k default) ∧
        ¬ MovesOn st.s (st.s.tasks.getD k default)) :
    A.s.tasks = finishedTasks st.s ∧ AttestFrame st A := by
  obtain ⟨X, -, hAF, ht, hend, hs, -⟩ := hC
  have hX : ∀ k, k ≤ (finishedTasks st.s).length → X k = X 0 := by
    intro k
    induction k with
    | zero => intro _; rfl
    | succ k ih =>
      intro hk
      have h := hs k (by omega)
      unfold SettleStep at h
      dsimp only at h
      rw [h.2.2 (hL k (by omega)).1 (hL k (by omega)).2, ih (by omega)]
  rw [← hend, hX _ (Nat.le_refl _)]
  exact ⟨ht, hAF⟩

/-- No line has a step at place 0. -/
theorem stepAt_zero (T : Task) : (stepAt T 0).2 = false := by
  unfold stepAt
  have h : ((0 : Int64) < 1) := by decide
  simp [h]

/-- A task before its first step (place 0) is neither rejoined nor moved on by the settle of the attestations: it
waits for its needs, and its first start is the engine's (`workflow.startReady`), a start and not a return (LEGION's
decision with CHECK, 2026-12-18 15:28Z, INFRA-3570). -/
theorem before_first_step_not_rejoined {s : State} {T : Task} (h0 : T.«at» = 0) :
    ¬ Rejoins s T ∧ ¬ MovesOn s T := by
  have hs : (stepAt T T.«at»).2 = false := by rw [h0]; exact stepAt_zero T
  refine ⟨?_, ?_⟩
  · rintro (c | c | c)
    · exact c.2.2.2.2 h0
    · have ho := c.2.1.2.2.2.1
      rw [hs] at ho
      exact Bool.false_ne_true ho
    · have ho := c.2.2.2.2.2.1
      rw [hs] at ho
      exact Bool.false_ne_true ho
  · intro c
    have ho := c.1.2.2.2.1
    rw [hs] at ho
    exact Bool.false_ne_true ho

/-- The settle's step of a task before its first step leaves the stepping as it found it: no task before its first
step is rejoined, and none moves on. -/
theorem step_before_first_step {st X Y : Stepping} {k : Nat} (h : SettleStep st k X Y)
    (h0 : (st.s.tasks.getD k default).«at» = 0) : Y = X := by
  unfold SettleStep at h
  dsimp only at h
  obtain ⟨hr, hm⟩ := before_first_step_not_rejoined (s := st.s) h0
  exact h.2.2 hr hm

/-! ## The chain fixes the settle -/

/-- Two whole outputs of an entry, or of a move past the last place, are one. -/
theorem entryOutput_unique {next : State} {last : Core.EffectID} {ra : List AgentOccupant}
    {before suffix : List Effect} {s1 s2 : State} {e1 e2 : List Effect}
    (h1 : EntryOutput next last ra before suffix s1 e1) (h2 : EntryOutput next last ra before suffix s2 e2) :
    s1 = s2 ∧ e1 = e2 :=
  ⟨h1.1.trans h2.1.symm, h1.2.trans h2.2.symm⟩

theorem two_ways {P Q1 Q2 R1 R2 G : Prop} (a1 : P → Q1) (a2 : ¬ P → R1) (b1 : P → Q2) (b2 : ¬ P → R2)
    (hq : Q1 → Q2 → G) (hr : R1 → R2 → G) : G :=
  (Classical.em P).elim (fun p => hq (a1 p) (b1 p)) (fun p => hr (a2 p) (b2 p))

theorem two_bools {b : Bool} {Q1 Q2 R1 R2 G : Prop} (a1 : b = true → Q1) (a2 : b = false → R1)
    (b1 : b = true → Q2) (b2 : b = false → R2) (hq : Q1 → Q2 → G) (hr : R1 → R2 → G) : G := by
  cases b
  · exact hr (a2 rfl) (b2 rfl)
  · exact hq (a1 rfl) (b1 rfl)

/-- An entry fixes its output: its cases cover every stepping and each states its output whole. -/
theorem entry_unique {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s1 s2 : State} {e1 e2 : List Effect}
    (h1 : Entry B i T' mb c reason ended suffix s1 e1) (h2 : Entry B i T' mb c reason ended suffix s2 e2) :
    s1 = s2 ∧ e1 = e2 := by
  unfold Entry at h1 h2
  dsimp only at h1 h2
  obtain ⟨a1, a2, a3, a4, a5, a6, a7, a8⟩ := h1
  obtain ⟨b1, b2, b3, b4, b5, b6, b7, b8⟩ := h2
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · cases hg : (grouped T' && isStepPlace T' T'.«at»)
      · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
        · exact entryOutput_unique (a3 hh hc hg ha) (b3 hh hc hg ha)
        · refine two_ways (a4 hh hc hg ha)
            (fun hb => And.intro (a5 hh hc hg ha hb) (And.intro (a6 hh hc hg ha hb) (a7 hh hc hg ha hb)))
            (b4 hh hc hg ha)
            (fun hb => And.intro (b5 hh hc hg ha hb) (And.intro (b6 hh hc hg ha hb) (b7 hh hc hg ha hb)))
            entryOutput_unique ?_
          rintro ⟨x5, x6, x7⟩ ⟨y5, y6, y7⟩
          refine two_bools x5 (fun ht => And.intro (x6 ht) (x7 ht)) y5 (fun ht => And.intro (y6 ht) (y7 ht))
            entryOutput_unique ?_
          rintro ⟨x6, x7⟩ ⟨y6, y7⟩
          exact two_bools x6 x7 y6 y7 entryOutput_unique entryOutput_unique
      · exact entryOutput_unique (a8 hh hc hg) (b8 hh hc hg)
    · exact entryOutput_unique (a2 hh hc) (b2 hh hc)
  · exact entryOutput_unique (a1 hh) (b1 hh)

/-- A move fixes its output. -/
theorem movesFrom_unique {s : State} {B : Stepping} {i : Nat} {c : Handoff} {e : Notice} {w : StepRecord}
    {s1 s2 : State} {e1 e2 : List Effect} (h1 : MovesFrom s B i c e w s1 e1) (h2 : MovesFrom s B i c e w s2 e2) :
    s1 = s2 ∧ e1 = e2 := by
  unfold MovesFrom at h1 h2
  dsimp only at h1 h2
  by_cases hl : (B.s.tasks.getD i default).«at» + 1 > Int64.ofNat (B.s.tasks.getD i default).line.length
  · exact entryOutput_unique (h1.1 hl) (h2.1 hl)
  · exact entry_unique (h1.2 hl) (h2.2 hl)

theorem stepping_eq {a b : Stepping} (hs : a.s = b.s) (he : a.effects = b.effects) (ha : a.«at» = b.«at»)
    (hg : a.group = b.group) (hc : a.carry = b.carry) : a = b := by
  cases a
  cases b
  dsimp only at hs he ha hg hc
  subst hs he ha hg hc
  rfl

/-- A task's move fixes the stepping it leaves. -/
theorem movedStep_unique {st : Stepping} {k : Nat} {X Y1 Y2 : Stepping} (h1 : MovedStep st k X Y1)
    (h2 : MovedStep st k X Y2) : Y1 = Y2 := by
  unfold MovedStep at h1 h2
  dsimp only at h1 h2
  cases ht : X.group
  case some g =>
    rw [ht] at h1 h2
    exact h1.trans h2.symm
  rw [ht] at h1 h2
  by_cases hg : ¬ GateRead (st.s.tasks.getD k default) ∨ GateOpensAt X k
  · obtain ⟨-, -, a1, e1, m1, f1, g1, c1⟩ := h1.1 hg
    obtain ⟨-, -, a2, e2, m2, f2, g2, c2⟩ := h2.1 hg
    obtain ⟨hs, he⟩ := movesFrom_unique m1 m2
    exact stepping_eq hs (by rw [f1, f2, he]) (a1.trans a2.symm) (g1.trans g2.symm) (c1.trans c2.symm)
  · have hr : GateRead (st.s.tasks.getD k default) := Decidable.byContradiction fun h => hg (Or.inl h)
    have hn : ¬ GateOpensAt X k := fun h => hg (Or.inr h)
    have e1 : Y1 = waitAttestation (gateRead X k) k := (h1.2 hr hn).2.2.2
    have e2 : Y2 = waitAttestation (gateRead X k) k := (h2.2 hr hn).2.2.2
    rw [e1, e2]

/-- A task's settle fixes the stepping it leaves. -/
theorem settleStep_unique {st : Stepping} {k : Nat} {X Y1 Y2 : Stepping} (h1 : SettleStep st k X Y1)
    (h2 : SettleStep st k X Y2) : Y1 = Y2 := by
  unfold SettleStep at h1 h2
  dsimp only at h1 h2
  by_cases hr : Rejoins st.s (st.s.tasks.getD k default)
  · cases hok : (stepAt (st.s.tasks.getD k default) (firstAttesting (st.s.tasks.getD k default))).2
    · rw [(h1.1 hr).2 hok, (h2.1 hr).2 hok]
    · rw [(h1.1 hr).1 hok, (h2.1 hr).1 hok]
  · by_cases hm : MovesOn st.s (st.s.tasks.getD k default)
    · exact movedStep_unique (h1.2.1 hm) (h2.2.1 hm)
    · rw [h1.2.2 hr hm, h2.2.2 hr hm]

/-- doc.go lines 651-663: the chain fixes the settle. Two chains from one input end at one stepping: both start from the
rounds whole, and each task's step fixes the stepping it leaves. -/
theorem chain_determines {st A A' : Stepping} (h : SettleChain st A) (h' : SettleChain st A') : A = A' := by
  obtain ⟨X, -, -, -, hend, hs, hR⟩ := h
  obtain ⟨X', -, -, -, hend', hs', hR'⟩ := h'
  have e0 : X 0 = roundsWritten (st.s.tasks.length + 1) st := hR
  have e0' : X' 0 = roundsWritten (st.s.tasks.length + 1) st := hR'
  have key : ∀ k, k ≤ (finishedTasks st.s).length → X k = X' k := by
    intro k
    induction k with
    | zero => intro _; rw [e0, e0']
    | succ k ih =>
      intro hk
      have h1 := hs k (by omega)
      rw [ih (by omega)] at h1
      exact settleStep_unique h1 (hs' k (by omega))
  rw [← hend, ← hend', key _ (Nat.le_refl _)]

/-- Where the tasks' ids are distinct, a chain from an attesting input whose tree does not linger is the copy's pass
of the settle (`settlePass`). -/
theorem chain_is_the_copy {st A : Stepping} (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) (h : SettleChain st A) : A = settlePass st :=
  chain_determines h (settle_chain st hN ha hlin)

/-- info: 'Workflow.SettleAttest.chain_left' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms chain_left
/-- info: 'Workflow.SettleAttest.before_first_step_not_rejoined' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms before_first_step_not_rejoined
/-- info: 'Workflow.SettleAttest.step_before_first_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_before_first_step
/-- info: 'Workflow.SettleAttest.gateOpensAt_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gateOpensAt_iff
/-- info: 'Workflow.SettleAttest.moveOn_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveOn_other
/-- info: 'Workflow.SettleAttest.DoneInv.move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms DoneInv.move

theorem settle_rule (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∃ m, (settlePass st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      AttestRule st j ((settlePass st).s.tasks.getD j default) m := by
  have hL := settle_loop st hN ha hlin
  have hlen : (finishAttested st).s.tasks.length = st.s.tasks.length :=
    length_of_ids (whole_finishAttested st).1.2.2.1
  obtain ⟨m, hm, -⟩ := hL.1.1.2.2.2
  refine ⟨m, hm, fun j hj => ⟨fun hp hc => ?_, fun c hok => ⟨fun hv => ?_, fun hv => ?_⟩, fun c hg => ?_,
    fun c g1 g2 => ?_, fun hd => ?_, fun hp hd => ?_, fun hd hnd => hL.2.2.2.2.2.2 j hd hnd⟩⟩
  · have hS := finishAttested_done st hj hp hc
    rw [hL.2.1 j (by rw [hS])]
    exact hS
  · obtain ⟨h1, l, hl, hj'⟩ := ((hL.2.2.2.1 j (by rw [hlen]; exact hj)).1 c hok).1 hv
    rw [hm] at hl
    have := List.append_cancel_left hl
    subst this
    exact ⟨h1, hj'⟩
  · exact ((hL.2.2.2.1 j (by rw [hlen]; exact hj)).1 c hok).2 hv
  · have hM := (hL.2.2.2.1 j (by rw [hlen]; exact hj)).2 c
    by_cases hGroup : (settleAt st j).group.isSome = true
    · rw [ite_eq_left hGroup] at hM ⊢
      exact hM
    · rw [ite_eq_right hGroup] at hM ⊢
      obtain ⟨⟨l, hl, he⟩, hmv⟩ := hM.1 hg
      rw [hm] at hl hmv
      have := List.append_cancel_left hl
      subst this
      exact ⟨he, hmv⟩
  · have hM := (hL.2.2.2.1 j (by rw [hlen]; exact hj)).2 c
    by_cases hGroup : (settleAt st j).group.isSome = true
    · rw [ite_eq_left hGroup] at hM ⊢
      exact hM
    · rw [ite_eq_right hGroup] at hM ⊢
      exact hM.2 g1 g2
  · rw [← finishAttested_tasks] at hd ⊢
    exact hL.2.1 j hd
  · rw [← hm]
    exact settle_reads st hN ha hlin j hj hp hd

/-- An attesting plan with one task `x` that implements, passed at head `h` with its own head covered, the read having
compared the inputs `x` needs now (none): its attestation is complete. -/
def completeCase : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [{ (default : Task) with
        id := "x", line := [dupStep], «at» := 1, state := TaskPassed, passedHead := "h", joinedHead := "h",
        joinedInputs := [{ key := "head:x", head := "h" }], readComparedKnown := true }] },
    effects := [], «at» := 0 }

/-- An attesting plan where `i` implements and passed at head `h1`, and `a` implements nothing, attests at its one
place and runs idle with a join of no head: its join is ready and no longer current. -/
def rejoinCase : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [
        { (default : Task) with id := "i", line := [dupStep], «at» := 1, state := TaskPassed, passedHead := "h1" },
        { (default : Task) with
          id := "a", needs := ["i"], «at» := 1, state := TaskRunning,
          line := [{ (default : LineStep) with phase := Testing, role := Tester, attests := true }] }] },
    effects := [], «at» := 0 }

/-- An attesting plan where `m` waits for attestation at its implementing place, its last step, before its merge, its
implementer row completed, and `o` is not done: `m`'s move reads the merge's gate, which `o` keeps shut. -/
def gateCase : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [
        { (default : Task) with
          id := "m", «at» := 1, state := TaskRunning, wait := WaitAttestation,
          line := [dupStep, { (default : LineStep) with phase := Merging, role := Merger }] },
        { (default : Task) with id := "o", line := [dupStep], «at» := 1, state := TaskRunning }],
      rows := [{ (default : Row) with task := "m", place := 1, role := Implementer, completed := 1 }] },
    effects := [], «at» := 0 }

/-- `gateCase` with `o` done and `m`'s attestation complete, its head passed and joined at `h`: `m`'s move reads the
merge's gate, which opens. -/
def gateOpenCase : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [
        { (default : Task) with
          id := "m", «at» := 1, state := TaskRunning, wait := WaitAttestation, passedHead := "h", joinedHead := "h",
          joinedInputs := [{ key := "head:m", head := "h" }], readComparedKnown := true,
          line := [dupStep, { (default : LineStep) with phase := Merging, role := Merger }] },
        { (default : Task) with id := "o", line := [dupStep], «at» := 1, state := TaskDone }],
      rows := [{ (default : Row) with task := "m", place := 1, role := Implementer, completed := 1 }] },
    effects := [], «at» := 0 }

/-- Where `T` moves on past its last place, it is left waiting for nothing: done or passed (doc.go line 551). -/
theorem movedOn_last_wait {st : Stepping} {j : Nat} {outT : Task} {effs : List Effect} (h : MovedOn st j outT effs)
    (hl : (st.s.tasks.getD j default).«at» + 1 > Int64.ofNat (st.s.tasks.getD j default).line.length) :
    outT.wait = "" := by
  obtain ⟨s', effs', -, -, h3, h4, -, h6⟩ := h
  generalize passedFrom (settleAt st j) j = B at h3 h4
  unfold MovesFrom at h4
  dsimp only at h4
  rw [h3] at h4
  have hs := (h4.1 hl).1
  have hw : (s'.tasks.getD j default).wait = "" := by
    rw [hs]
    dsimp only
    by_cases hj : j < B.s.tasks.length
    · rw [getD_set_self hj]
    · rw [getD_out_of_range (by rw [List.length_set]; exact hj)]
      rfl
  rcases h6 with h6 | ⟨-, h6⟩
  · rw [h6]; exact hw
  · rw [h6]

/-- An entry leaves the entered task at the place it enters. -/
theorem entry_task_at {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) (hi : i < B.s.tasks.length) :
    (s'.tasks.getD i default).«at» = T'.«at» := by
  have hw : ∀ X : Task, X.«at» = T'.«at» → ((B.s.tasks.set i X).getD i default).«at» = T'.«at» := fun X hX => by
    rw [getD_set_self hi]; exact hX
  have hwait : (if HoldPoint T' then { T' with retroHeldTold := [] } else T').«at» = T'.«at» := by split <;> rfl
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → s'.tasks = next.tasks :=
    fun ho => by rw [ho.1]
  have hG := entry_group_tasks h
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, -⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · cases hg : (grouped T' && isStepPlace T' T'.«at»)
      · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
        · rw [hout (h3 hh hc hg ha)]; exact hw _ rfl
        · refine by_prop (h4 hh hc hg ha)
            (fun hb => And.intro (h5 hh hc hg ha hb) (And.intro (h6 hh hc hg ha hb) (h7 hh hc hg ha hb)))
            (fun ho => by rw [hout ho]; exact hw _ hwait) (fun hr => ?_)
          obtain ⟨i5, i6, i7⟩ := hr
          refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => by rw [hout ho]; exact hw _ hwait)
            (fun hr => ?_)
          obtain ⟨j6, j7⟩ := hr
          exact by_bool j6 j7 (fun ho => by rw [hout ho]; exact hw _ hwait)
            (fun ho => by rw [hout ho]; exact hw _ hwait)
      · rw [hG hh hc hg]; exact hw _ (groupWaiting_at T')
    · rw [hout (h2 hh hc)]; exact hw _ rfl
  · rw [hout (h1 hh)]; exact hw _ rfl

/-- A move from `B` of the task at index `k`, its pass `T` with its wait left: past the last place it waits for
nothing; else it stands at the next place. -/
theorem movesFrom_task {s : State} {B : Stepping} {k : Nat} {c : Handoff} {e : Notice} {w : StepRecord}
    {s' : State} {effs : List Effect} {T : Task} (h : MovesFrom s B k c e w s' effs)
    (hB : B.s.tasks.getD k default = { T with wait := "" }) (hk : k < B.s.tasks.length) :
    (T.«at» + 1 > Int64.ofNat T.line.length → (s'.tasks.getD k default).wait = "") ∧
    (¬ T.«at» + 1 > Int64.ofNat T.line.length → (s'.tasks.getD k default).«at» = T.«at» + 1) := by
  unfold MovesFrom at h
  dsimp only at h
  rw [hB] at h
  refine ⟨fun hl => ?_, fun hl => ?_⟩
  · rw [(h.1 hl).1]
    dsimp only
    rw [getD_set_self hk]
  · exact entry_task_at (h.2 hl) hk

/-- Past the last place a move leaves the task passed or done (doc.go line 551). -/
theorem movesFrom_last_state {s : State} {B : Stepping} {k : Nat} {c : Handoff} {e : Notice} {w : StepRecord}
    {s' : State} {effs : List Effect} {T : Task} (h : MovesFrom s B k c e w s' effs)
    (hB : B.s.tasks.getD k default = { T with wait := "" }) (hk : k < B.s.tasks.length)
    (hl : T.«at» + 1 > Int64.ofNat T.line.length) :
    (s'.tasks.getD k default).state = TaskPassed ∨ (s'.tasks.getD k default).state = TaskDone := by
  unfold MovesFrom at h
  dsimp only at h
  rw [hB] at h
  rw [(h.1 hl).1]
  dsimp only
  rw [getD_set_self hk]
  unfold doneState
  split
  · exact Or.inl rfl
  · exact Or.inr rfl

/-- While a task of `st` verifies, the settle's last pass returns and rejoins nothing (LEGION's rule): it
leaves `st` but for the tasks, and each task as it was, or, where the pass names it (`returnsLacking`, `rejoinsUnread`),
as it was or waiting for that verifying (`verifyingHeld`); a task its return case names, which has an implementing
place, and a task its rejoin case names, which the rejoin reaches with an attesting step to go back to, wait for that
verifying: the hold records the wait. -/
theorem returnLacking_verifying_full (st : Stepping) (hnd : (st.s.tasks.map (·.id)).Nodup)
    (hv : aTaskVerifies st.s.tasks = true) :
    ∃ L : List Task, returnLacking st = { st with
        s.tasks := L, s.runningAgents := (returnLacking st).s.runningAgents } ∧
      L.map (·.id) = st.s.tasks.map (·.id) ∧
      ∀ j < st.s.tasks.length,
        (returnsLacking st.s (st.s.tasks.getD j default) = true →
          lastImplementation (st.s.tasks.getD j default) ≠ 0 →
          L.getD j default = verifyingHeld (st.s.tasks.getD j default)) ∧
        (rejoinsUnread st.s (st.s.tasks.getD j default) = true →
          (returnsLacking st.s (st.s.tasks.getD j default) = false ∨
            lastImplementation (st.s.tasks.getD j default) = 0) →
          implements (st.s.tasks.getD j default) = false →
          (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
          L.getD j default = verifyingHeld (st.s.tasks.getD j default)) ∧
        ((returnsLacking st.s (st.s.tasks.getD j default) = true ∨
            rejoinsUnread st.s (st.s.tasks.getD j default) = true) →
          L.getD j default = st.s.tasks.getD j default ∨ L.getD j default = verifyingHeld (st.s.tasks.getD j default)) ∧
        (returnsLacking st.s (st.s.tasks.getD j default) = false →
          rejoinsUnread st.s (st.s.tasks.getD j default) = false → L.getD j default = st.s.tasks.getD j default) := by
  rw [returnLacking_eq]
  split
  · rename_i hg
    simp only [Bool.or_eq_true, Bool.not_eq_true'] at hg
    refine ⟨st.s.tasks, rfl, rfl, fun j _ => ⟨fun hr _ => ?_, fun hu _ _ _ => ?_, fun _ => Or.inl rfl,
      fun _ _ => rfl⟩⟩
    · exfalso
      unfold returnsLacking at hr
      rcases hg with hg | hg <;> simp [hg] at hr
    · exfalso
      unfold rejoinsUnread at hu
      rcases hg with hg | hg <;> simp [hg] at hu
  · let X := fun j => st.s.tasks.getD j default
    let scan (L : List Task) (agents : List AgentOccupant) : Stepping := { st with
      s.tasks := L, s.runningAgents := agents }
    let P : Nat → Stepping → Prop := fun n x =>
      ∃ L : List Task, ∃ agents : List AgentOccupant, x = scan L agents ∧ L.map (·.id) = st.s.tasks.map (·.id) ∧
        aTaskVerifies L = true ∧
        ∀ j < st.s.tasks.length,
          (j < n → returnsLacking st.s (X j) = true → lastImplementation (X j) ≠ 0 →
            L.getD j default = verifyingHeld (X j)) ∧
          (j < n → rejoinsUnread st.s (X j) = true →
            (returnsLacking st.s (X j) = false ∨ lastImplementation (X j) = 0) → implements (X j) = false →
            (stepAt (X j) (firstAttesting (X j))).2 = true → L.getD j default = verifyingHeld (X j)) ∧
          (j < n → (returnsLacking st.s (X j) = true ∨ rejoinsUnread st.s (X j) = true) →
            L.getD j default = X j ∨ L.getD j default = verifyingHeld (X j)) ∧
          (¬ (j < n ∧ (returnsLacking st.s (X j) = true ∨ rejoinsUnread st.s (X j) = true)) →
            L.getD j default = X j)
    have h0 : P 0 st := ⟨st.s.tasks, st.s.runningAgents, rfl, rfl, hv, fun j _ =>
      ⟨fun h => absurd h (Nat.not_lt_zero _), fun h => absurd h (Nat.not_lt_zero _),
        fun h => absurd h (Nat.not_lt_zero _), fun _ => rfl⟩⟩
    obtain ⟨L, agents, hL, hids, -, hall⟩ := SettleFrame.forIn_pos st.s.tasks st
        (fun t p => pure (ForInStep.yield (lackingStep st.s t p))) P h0 (by
      intro n hn x hx
      refine ⟨lackingStep st.s (st.s.tasks.getD n default) x, rfl, ?_⟩
      obtain ⟨L, agents, rfl, hids, hvx, hall⟩ := hx
      have hlenx : L.length = st.s.tasks.length := by simpa using congrArg List.length hids
      have hxn : L.getD n default = X n := (hall n hn).2.2.2 (by omega)
      have hkk : (taskIndex L (st.s.tasks.getD n default).id).1 = n := by
        have h1 : (L.getD n default).id = (st.s.tasks.getD n default).id := by rw [hxn]
        rw [← h1, SettleFrame.taskIndex_nodup (by rw [hids]; exact hnd) (by omega)]
      have hlt : lackingTask (scan L agents) (st.s.tasks.getD n default) = X n := by
        show L.getD (taskIndex L (st.s.tasks.getD n default).id).1 default = X n
        rw [hkk, hxn]
      -- the step: as it was, the pass not naming the task; as it was or waiting for the verifying, the task named but
      -- not returned with an implementing place, and waiting for it where the rejoin reaches it with a step to go back
      -- to; or waiting for the verifying, the task returned
      have hstep : (lackingStep st.s (st.s.tasks.getD n default) (scan L agents) =
            scan L agents ∧ ¬ (returnsLacking st.s (X n) = true ∨ rejoinsUnread st.s (X n) = true)) ∨
          ((returnsLacking st.s (X n) = true ∨ rejoinsUnread st.s (X n) = true) ∧
            ¬ (returnsLacking st.s (X n) = true ∧ lastImplementation (X n) ≠ 0) ∧
            (lackingStep st.s (st.s.tasks.getD n default) (scan L agents) = scan L agents ∨
              lackingStep st.s (st.s.tasks.getD n default) (scan L agents) = waitVerifying (scan L agents) n) ∧
            (rejoinsUnread st.s (X n) = true → implements (X n) = false →
              (stepAt (X n) (firstAttesting (X n))).2 = true →
              lackingStep st.s (st.s.tasks.getD n default) (scan L agents) = waitVerifying (scan L agents) n)) ∨
          (returnsLacking st.s (X n) = true ∧
            lackingStep st.s (st.s.tasks.getD n default) (scan L agents) = waitVerifying (scan L agents) n) := by
        unfold lackingStep
        by_cases hg : (returnsLacking st.s (st.s.tasks.getD n default) &&
            lastImplementation (lackingTask (scan L agents) (st.s.tasks.getD n default)) != 0) = true
        · have hr0 := hg
          simp only [Bool.and_eq_true] at hr0
          rw [if_pos hg, if_pos hv]
          refine Or.inr (Or.inr ⟨hr0.1, ?_⟩)
          show waitVerifying _ (taskIndex L (st.s.tasks.getD n default).id).1 = _
          rw [hkk]
        · have hnr : ¬ (returnsLacking st.s (X n) = true ∧ lastImplementation (X n) ≠ 0) := by
            rintro ⟨h1, h2⟩
            apply hg
            rw [hlt]
            simp only [Bool.and_eq_true, bne_iff_ne, ne_eq]
            exact ⟨h1, h2⟩
          rw [if_neg hg]
          by_cases hu : rejoinsUnread st.s (st.s.tasks.getD n default) = true
          · rw [if_pos hu]
            refine Or.inr (Or.inl ⟨Or.inr hu, hnr, ?_, fun _ hi hok => ?_⟩)
            · show rejoinAttester _ (taskIndex L (st.s.tasks.getD n default).id).1 = _ ∨
                rejoinAttester _ (taskIndex L (st.s.tasks.getD n default).id).1 = _
              rw [hkk]
              exact rejoin_of_verifying _ n hvx
            · show rejoinAttester _ (taskIndex L (st.s.tasks.getD n default).id).1 = _
              rw [hkk]
              have hi' : implements (L.getD n default) = false := by rw [hxn]; exact hi
              have hok' : (stepAt (L.getD n default) (firstAttesting (L.getD n default))).2 = true := by
                rw [hxn]; exact hok
              exact rejoin_verifying _ n hi' hok' hvx
          · rw [if_neg hu]
            by_cases hr : returnsLacking st.s (X n) = true
            · exact Or.inr (Or.inl ⟨Or.inl hr, hnr, Or.inl rfl, fun hu' => absurd hu' hu⟩)
            · exact Or.inl ⟨rfl, fun h => h.elim hr hu⟩
      -- the waiting task, after the wait for the verifying at `n`, is the held one
      have hself : (waitVerifying (scan L agents) n).s.tasks.getD n default = verifyingHeld (X n) := by
        rw [waitVerifying_getD_self _ n (by show n < L.length; omega)]
        show verifyingHeld (L.getD n default) = _
        rw [hxn]
      -- the stepping after the wait for the verifying at `n`, a task the pass names
      have hwait : (returnsLacking st.s (X n) = true ∨ rejoinsUnread st.s (X n) = true) →
          P (n + 1) (waitVerifying (scan L agents) n) := by
        intro hnamed
        let out := waitVerifying (scan L agents) n
        have hW := waitVerifying_tasks (scan L agents) n
        refine ⟨out.s.tasks, out.s.runningAgents, ?_, hW.2.1.trans hids,
          (waitVerifying_aTaskVerifies _ n).trans hvx, fun j hj => ⟨fun hjn hjr hji => ?_,
            fun hjn hju hjl hjm hjo => ?_, fun hjn hjr => ?_, fun hnot' => ?_⟩⟩
        · dsimp only [out]
          rcases waitVerifying_cases (scan L agents) n with e | ⟨-, e⟩ <;> rw [e] <;> rfl
        · by_cases hjn' : j = n
          · subst hjn'; exact hself
          · rcases waitVerifying_getD (scan L agents) n j with e | ⟨hjn'', -⟩
            · rw [e]; exact (hall j hj).1 (by omega) hjr hji
            · exact absurd hjn'' hjn'
        · by_cases hjn' : j = n
          · subst hjn'; exact hself
          · rcases waitVerifying_getD (scan L agents) n j with e | ⟨hjn'', -⟩
            · rw [e]; exact (hall j hj).2.1 (by omega) hju hjl hjm hjo
            · exact absurd hjn'' hjn'
        · by_cases hjn' : j = n
          · subst hjn'; exact Or.inr hself
          · rcases waitVerifying_getD (scan L agents) n j with e | ⟨hjn'', -⟩
            · rw [e]; exact (hall j hj).2.2.1 (by omega) hjr
            · exact absurd hjn'' hjn'
        · by_cases hjn' : j = n
          · subst hjn'; exact absurd ⟨Nat.lt_succ_self _, hnamed⟩ hnot'
          · rcases waitVerifying_getD (scan L agents) n j with e | ⟨hjn'', -⟩
            · rw [e]; exact (hall j hj).2.2.2 fun ⟨_, h2⟩ => hnot' ⟨by omega, h2⟩
            · exact absurd hjn'' hjn'
      rcases hstep with ⟨he, hnot⟩ | ⟨hnamed, hnr, he | he, he4⟩ | ⟨hr, he⟩
      · rw [he]
        refine ⟨L, agents, rfl, hids, hvx, fun j hj => ⟨fun hjn hjr hji => ?_, fun hjn hju hjl hjm hjo => ?_,
          fun hjn hjr => ?_, fun hnot' => ?_⟩⟩
        · by_cases hjn' : j = n
          · subst hjn'; exact absurd (Or.inl hjr) hnot
          · exact (hall j hj).1 (by omega) hjr hji
        · by_cases hjn' : j = n
          · subst hjn'; exact absurd (Or.inr hju) hnot
          · exact (hall j hj).2.1 (by omega) hju hjl hjm hjo
        · by_cases hjn' : j = n
          · subst hjn'; exact absurd hjr hnot
          · exact (hall j hj).2.2.1 (by omega) hjr
        · by_cases hjn' : j = n
          · subst hjn'; exact hxn
          · exact (hall j hj).2.2.2 fun ⟨_, h2⟩ => hnot' ⟨by omega, h2⟩
      · rw [he]
        refine ⟨L, agents, rfl, hids, hvx, fun j hj => ⟨fun hjn hjr hji => ?_, fun hjn hju hjl hjm hjo => ?_,
          fun hjn hjr => ?_, fun hnot' => ?_⟩⟩
        · by_cases hjn' : j = n
          · subst hjn'; exact absurd ⟨hjr, hji⟩ hnr
          · exact (hall j hj).1 (by omega) hjr hji
        · by_cases hjn' : j = n
          · subst hjn'
            have hx : waitVerifying (scan L agents) j = scan L agents :=
              (he4 hju hjm hjo).symm.trans he
            have := congrArg (fun y : Stepping => y.s.tasks.getD j default) hx
            exact this.symm.trans hself
          · exact (hall j hj).2.1 (by omega) hju hjl hjm hjo
        · by_cases hjn' : j = n
          · subst hjn'; exact Or.inl hxn
          · exact (hall j hj).2.2.1 (by omega) hjr
        · by_cases hjn' : j = n
          · subst hjn'; exact absurd ⟨Nat.lt_succ_self _, hnamed⟩ hnot'
          · exact (hall j hj).2.2.2 fun ⟨_, h2⟩ => hnot' ⟨by omega, h2⟩
      · rw [he]; exact hwait hnamed
      · rw [he]; exact hwait (Or.inl hr))
    refine ⟨L, ?_, hids, fun j hj => ⟨(hall j hj).1 hj, (hall j hj).2.1 hj, (hall j hj).2.2.1 hj,
      fun hr hu => (hall j hj).2.2.2 ?_⟩⟩
    · rw [hL]
    rintro ⟨-, h | h⟩
    · exact absurd (h.symm.trans hr) (by decide)
    · exact absurd (h.symm.trans hu) (by decide)

/-- `returnLacking_verifying_full` without the rejoin's exact form. -/
theorem returnLacking_verifying (st : Stepping) (hnd : (st.s.tasks.map (·.id)).Nodup)
    (hv : aTaskVerifies st.s.tasks = true) :
    ∃ L : List Task, returnLacking st = { st with
        s.tasks := L, s.runningAgents := (returnLacking st).s.runningAgents } ∧
      L.map (·.id) = st.s.tasks.map (·.id) ∧
      ∀ j < st.s.tasks.length,
        (returnsLacking st.s (st.s.tasks.getD j default) = true →
          lastImplementation (st.s.tasks.getD j default) ≠ 0 →
          L.getD j default = verifyingHeld (st.s.tasks.getD j default)) ∧
        ((returnsLacking st.s (st.s.tasks.getD j default) = true ∨
            rejoinsUnread st.s (st.s.tasks.getD j default) = true) →
          L.getD j default = st.s.tasks.getD j default ∨ L.getD j default = verifyingHeld (st.s.tasks.getD j default)) ∧
        (returnsLacking st.s (st.s.tasks.getD j default) = false →
          rejoinsUnread st.s (st.s.tasks.getD j default) = false → L.getD j default = st.s.tasks.getD j default) := by
  obtain ⟨L, hL, hids, hall⟩ := returnLacking_verifying_full st hnd hv
  exact ⟨L, hL, hids, fun j hj => ⟨(hall j hj).1, (hall j hj).2.2.1, (hall j hj).2.2.2⟩⟩

/-- While a task verifies, a task the settle's last pass would rejoin (`rejoinsUnread`), not returned with an
implementing place, implementing nothing and with an attesting step to go back to, waits for that verifying. -/
theorem returnLacking_verifying_rejoin (st : Stepping) (hnd : (st.s.tasks.map (·.id)).Nodup)
    (hv : aTaskVerifies st.s.tasks = true) {j : Nat} (hj : j < st.s.tasks.length)
    (hu : rejoinsUnread st.s (st.s.tasks.getD j default) = true)
    (hr : returnsLacking st.s (st.s.tasks.getD j default) = false ∨ lastImplementation (st.s.tasks.getD j default) = 0)
    (hi : implements (st.s.tasks.getD j default) = false)
    (hok : (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true) :
    (returnLacking st).s.tasks.getD j default = verifyingHeld (st.s.tasks.getD j default) := by
  obtain ⟨L, hL, -, hall⟩ := returnLacking_verifying_full st hnd hv
  rw [hL]
  exact (hall j hj).2.1 hu hr hi hok

end SettleAttest

open SettleFrame SettleAttest

/--
One pass of doc.go's "To settle the attestations" (`settlePass`). It does nothing on a plan that does not attest
or a tree that lingers. Otherwise it keeps the keys, `movedAt` and task ids, and only adds effects `m`.
`pass_moves_frame` bounds which tasks it can change, a task held for a verifying (`holdable`: passed, or running and
waiting for its attestation) waiting for it among them, and `AttestRule` says what happens to each:
a passed task whose attestation is complete becomes done; an attester goes back to its first attesting place
under `RejoinsIdle`, `RejoinsWaiting` or `RejoinsUnjoined` where no task verifies, and is held for the verifying where
one does; another waiting task whose work stands moves on unless its merge gate is shut at its move, in which case it
keeps waiting.

`SettleChain` fixes the pass's output (`SettleDetermined.settle_moves_determines`). The full settle repeats this
pass until a pass changes nothing (`SettleFixpoint.settle_repeats`).

`hN` is the input's distinct-task-ids contract, as `settle_moves_frame` takes it.
-/
theorem settle_moves (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    let out := settlePass st
    ((st.s.attests = false ∨ st.s.lingers = true) → out = st) ∧
    out.s.applied = st.s.applied ∧ out.s.movedAt = st.s.movedAt ∧ out.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    ∃ m, out.effects = st.effects ++ m ∧
      (∀ j, out.s.tasks.getD j default = st.s.tasks.getD j default ∨
           out.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
           (((st.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st.s.tasks.getD j default) = false) ∧
            ((out.s.tasks.getD j default).wait = WaitAttestation ∨
             ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st.s.tasks.getD j default).id) ∨
                      (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id))) ∨
           (holdable (st.s.tasks.getD j default) = true ∧
            out.s.tasks.getD j default = { st.s.tasks.getD j default with wait := WaitVerifying })) ∧
      (st.s.attests = true → st.s.lingers = false →
        (∀ j, j < st.s.tasks.length → AttestRule st j (out.s.tasks.getD j default) m) ∧
        SettleChain st out) := by
  intro out
  obtain ⟨h1, h2, h3, h4, m, hm, hall⟩ := pass_moves_frame st hN
  refine ⟨h1, h2, h3, h4, m, hm, ?_, fun ha hl => ⟨fun j hj => ?_, settle_chain st hN ha hl⟩⟩
  · intro j
    rcases hall j with h | h | h | ⟨hp, -, -, he⟩
    · exact Or.inl h
    · exact Or.inr (Or.inl h)
    · exact Or.inr (Or.inr (Or.inl h))
    · exact Or.inr (Or.inr (Or.inr ⟨hp, he⟩))
  obtain ⟨m', hm', hr⟩ := settle_rule st hN ha hl
  rw [hm] at hm'
  have := List.append_cancel_left hm'
  subst this
  exact hr j hj

/-- The rule's cases are reached: in `completeCase` the passed task's attestation is complete and it is made done; in
`rejoinCase` task `a` goes back to its first attesting place and its join is asked; in `soloCase` the task waiting for
its attestation moves on where no gate is read, its step ends and it is left waiting for nothing; in `gateOpenCase`
the gate is read on the stepping at the move and opens, and the task moves on to its merge; in `gateCase` the gate is
read and shut, the task still waits for attestation and its step does not end. -/
theorem settle_moves_rule_coverage :
    AttestationComplete completeCase.s (completeCase.s.tasks.getD 0 default) ∧
    ((settlePass completeCase).s.tasks.getD 0 default).state = TaskDone ∧
    RejoinsIdle rejoinCase.s (rejoinCase.s.tasks.getD 1 default) ∧
    (settlePass rejoinCase).s.tasks.getD 1 default = Rejoined (rejoinCase.s.tasks.getD 1 default) ∧
    (settlePass rejoinCase).effects.any (fun f => f.kind == EffectJoin && f.join.task == "a") = true ∧
    SettleAttest.MovesOn soloCase.s (soloCase.s.tasks.getD 0 default) ∧ ¬ GateRead (soloCase.s.tasks.getD 0 default) ∧
    (settlePass soloCase).effects.any (fun f => f.kind == EffectEndStep && f.step.task == "x") = true ∧
    ((settlePass soloCase).s.tasks.getD 0 default).wait = "" ∧
    SettleAttest.MovesOn gateOpenCase.s (gateOpenCase.s.tasks.getD 0 default) ∧
    GateRead (gateOpenCase.s.tasks.getD 0 default) ∧ GateOpensAt (settleAt gateOpenCase 0) 0 ∧
    (settlePass gateOpenCase).effects.any (fun f => f.kind == EffectEndStep && f.step.task == "m") = true ∧
    ((settlePass gateOpenCase).s.tasks.getD 0 default).«at» = 2 ∧
    SettleAttest.MovesOn gateCase.s (gateCase.s.tasks.getD 0 default) ∧ GateRead (gateCase.s.tasks.getD 0 default) ∧
    ¬ GateOpensAt (settleAt gateCase 0) 0 ∧
    ((settlePass gateCase).s.tasks.getD 0 default).wait = WaitAttestation ∧
    (settlePass gateCase).effects.any (fun f => f.kind == EffectEndStep && f.step.task == "m") = false := by
  decide +kernel

namespace SettleAttest.MemberMoveTrace

def before : Stepping := { soloCase with group := some { place := 1 } }

/-- The ordinary settle would advance this task. Under a take it only records the member's move. -/
theorem witness :
    MovesOn before.s (before.s.tasks.getD 0 default) ∧
      settlePass before = { before with group := some { place := 1, reported := true } } ∧
      ¬ (settlePass before).effects.any (fun f => f.kind == EffectEndStep) := by
  refine ⟨by decide +kernel, stepping_eq ?_ ?_ ?_ ?_ ?_, by decide +kernel⟩ <;> decide +kernel

/-- The same task without a take has its step ended and advances. -/
theorem control :
    (settlePass soloCase).effects.any (fun f => f.kind == EffectEndStep) = true ∧
      ((settlePass soloCase).s.tasks.getD 0 default).wait = "" := by
  decide +kernel

/-- The three old projections do not determine a stepping's group. -/
theorem group_distinguishes :
    let a := before
    let b := { a with group := some { place := 1, reported := true } }
    a.s = b.s ∧ a.effects = b.effects ∧ a.«at» = b.«at» ∧ a.carry = b.carry ∧ a ≠ b := by
  refine ⟨rfl, rfl, rfl, rfl, ?_⟩
  intro h
  exact Bool.false_ne_true (congrArg (fun x : Stepping => (x.group.getD { place := 0 }).reported) h)

/-- The three old projections do not determine the reports carried by a stepping. -/
theorem carry_distinguishes :
    let a := soloCase
    let b := { a with carry := default :: a.carry }
    a.s = b.s ∧ a.effects = b.effects ∧ a.«at» = b.«at» ∧ a.group = b.group ∧ a ≠ b := by
  refine ⟨rfl, rfl, rfl, rfl, ?_⟩
  intro h
  exact Nat.ne_of_lt (Nat.lt_succ_self soloCase.carry.length) (congrArg (fun x : Stepping => x.carry.length) h)

end SettleAttest.MemberMoveTrace

/-- info: 'Workflow.SettleAttest.MemberMoveTrace.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.MemberMoveTrace.witness
/-- info: 'Workflow.SettleAttest.MemberMoveTrace.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.MemberMoveTrace.control
/-- info: 'Workflow.SettleAttest.MemberMoveTrace.group_distinguishes' does not depend on any axioms -/
#guard_msgs in #print axioms SettleAttest.MemberMoveTrace.group_distinguishes
/-- info: 'Workflow.SettleAttest.MemberMoveTrace.carry_distinguishes' does not depend on any axioms -/
#guard_msgs in #print axioms SettleAttest.MemberMoveTrace.carry_distinguishes

namespace Acceptance.Settle

/-- The body of `Workflow.settle_moves` for the input `st` and the output `out` (`settleMovesFor_copy` checks it is the
statement word for word). -/
def MovesBody (st out : Stepping) : Prop :=
    ((st.s.attests = false ∨ st.s.lingers = true) → out = st) ∧
    out.s.applied = st.s.applied ∧ out.s.movedAt = st.s.movedAt ∧ out.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    ∃ m, out.effects = st.effects ++ m ∧
      (∀ j, out.s.tasks.getD j default = st.s.tasks.getD j default ∨
           out.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
           (((st.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st.s.tasks.getD j default) = false) ∧
            ((out.s.tasks.getD j default).wait = WaitAttestation ∨
             ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st.s.tasks.getD j default).id) ∨
                      (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id))) ∨
           (holdable (st.s.tasks.getD j default) = true ∧
            out.s.tasks.getD j default = { st.s.tasks.getD j default with wait := WaitVerifying })) ∧
      (st.s.attests = true → st.s.lingers = false →
        (∀ j, j < st.s.tasks.length → AttestRule st j (out.s.tasks.getD j default) m) ∧
        SettleChain st out)

end Acceptance.Settle

/-- info: 'Workflow.settle_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_moves
/-- info: 'Workflow.settle_moves_rule_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_moves_rule_coverage
/-- info: 'Workflow.SettleAttest.settle_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.settle_rule
/-- info: 'Workflow.SettleAttest.settle_loop' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.settle_loop
/-- info: 'Workflow.SettleAttest.finishPass_tasks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.finishPass_tasks
/--
info: 'Workflow.SettleAttest.finishAttested_done' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms SettleAttest.finishAttested_done
/--
info: 'Workflow.SettleAttest.finishAttested_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms SettleAttest.finishAttested_keeps
/-- info: 'Workflow.SettleAttest.joinedCurrent_view' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.joinedCurrent_view
/-- info: 'Workflow.SettleAttest.rowsOf_moveOn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.rowsOf_moveOn
/-- info: 'Workflow.SettleAttest.moveOn_ends' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.moveOn_ends
/-- info: 'Workflow.SettleAttest.rejoin_exact' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.rejoin_exact
/--
info: 'Workflow.SettleAttest.finishAttested_tasks' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms SettleAttest.finishAttested_tasks
/-- info: 'Workflow.SettleAttest.settle_chain' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.settle_chain
/-- info: 'Workflow.SettleAttest.finishPass_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.finishPass_eq
/-- info: 'Workflow.SettleAttest.finishAttested_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.finishAttested_eq
/-- info: 'Workflow.SettleAttest.roundsFrame_of_write' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.roundsFrame_of_write
/-- info: 'Workflow.SettleAttest.mergeAttested_gateRead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.mergeAttested_gateRead
/-- info: 'Workflow.SettleAttest.held_writes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.held_writes
/--
info: 'Workflow.SettleAttest.passAttested_passedFrom' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms SettleAttest.passAttested_passedFrom
/-- info: 'Workflow.SettleAttest.moveOn_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.moveOn_moves
/-- info: 'Workflow.SettleAttest.entry_unique' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.entry_unique
/-- info: 'Workflow.SettleAttest.movesFrom_unique' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.movesFrom_unique
/-- info: 'Workflow.SettleAttest.movedStep_unique' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.movedStep_unique
/-- info: 'Workflow.SettleAttest.settleStep_unique' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.settleStep_unique
/-- info: 'Workflow.SettleAttest.chain_determines' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.chain_determines
/-- info: 'Workflow.SettleAttest.chain_is_the_copy' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.chain_is_the_copy
/-- info: 'Workflow.SettleAttest.tells_inner' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.tells_inner
/-- info: 'Workflow.SettleAttest.tells_outer' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.tells_outer
/-- info: 'Workflow.SettleAttest.queue_with_tasks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.queue_with_tasks
/-- info: 'Workflow.SettleAttest.reads_with_tasks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.reads_with_tasks
/-- info: 'Workflow.SettleAttest.reads_loop' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.reads_loop
/-- info: 'Workflow.SettleAttest.finishRounds_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.finishRounds_eq
/-- info: 'Workflow.SettleAttest.RoundsFrame.refl' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.RoundsFrame.refl
/-- info: 'Workflow.SettleAttest.RoundsFrame.trans' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.RoundsFrame.trans
/-- info: 'Workflow.SettleAttest.roundsFrame_emit_read' depends on axioms: [propext] -/
#guard_msgs in #print axioms SettleAttest.roundsFrame_emit_read
/-- info: 'Workflow.SettleAttest.roundsFrame_tasks' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.roundsFrame_tasks
/-- info: 'Workflow.SettleAttest.roundsFrame_queue' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.roundsFrame_queue
/-- info: 'Workflow.SettleAttest.roundsFrame_tell_emit' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.roundsFrame_tell_emit
/--
info: 'Workflow.SettleAttest.roundsFrame_tellInputHead' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms SettleAttest.roundsFrame_tellInputHead
/-- info: 'Workflow.SettleAttest.roundsFrame_finishPass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.roundsFrame_finishPass
/--
info: 'Workflow.SettleAttest.roundsFrame_finishAttested' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms SettleAttest.roundsFrame_finishAttested
/--
info: 'Workflow.SettleAttest.roundsWrite_finishAttested' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms SettleAttest.roundsWrite_finishAttested
/--
info: 'Workflow.SettleAttest.roundsFrame_mergeAttested' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms SettleAttest.roundsFrame_mergeAttested
/-- info: 'Workflow.SettleAttest.waitAttestation_setTasks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.waitAttestation_setTasks
/-- info: 'Workflow.SettleAttest.waitAttestation_attests' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.waitAttestation_attests
/-- info: 'Workflow.SettleAttest.roundsFrame_gateRead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.roundsFrame_gateRead
/-- info: 'Workflow.SettleAttest.keeps4_attests' does not depend on any axioms -/
#guard_msgs in #print axioms SettleAttest.keeps4_attests
/-- info: 'Workflow.SettleAttest.passedFrom_at' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.passedFrom_at
/-- info: 'Workflow.SettleAttest.passedFrom_attests' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.passedFrom_attests
/-- info: 'Workflow.SettleAttest.moveOn_at_through' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.moveOn_at_through
/-- info: 'Workflow.SettleAttest.movesFrom_congr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.movesFrom_congr
/-- info: 'Workflow.SettleAttest.entryOutput_unique' does not depend on any axioms -/
#guard_msgs in #print axioms SettleAttest.entryOutput_unique
/-- info: 'Workflow.SettleAttest.two_ways' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.two_ways
/-- info: 'Workflow.SettleAttest.two_bools' does not depend on any axioms -/
#guard_msgs in #print axioms SettleAttest.two_bools
/-- info: 'Workflow.SettleAttest.stepping_eq' does not depend on any axioms -/
#guard_msgs in #print axioms SettleAttest.stepping_eq
/-- info: 'Workflow.SettleAttest.movedOn_last_wait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.movedOn_last_wait
/-- info: 'Workflow.SettleAttest.movesFrom_task' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.movesFrom_task
/-- info: 'Workflow.SettleAttest.movesFrom_last_state' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.movesFrom_last_state
/-- info: 'Workflow.SettleAttest.movesFrom_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.movesFrom_other

end Workflow
