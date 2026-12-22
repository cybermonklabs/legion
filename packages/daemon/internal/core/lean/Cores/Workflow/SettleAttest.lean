import Cores.Workflow.GateRules
import Cores.Workflow.Proofs

/-!
# The settle of the attestations, read from doc.go: `settle_moves`

One settle pass finishes completed attestations, rejoins an attester (carried before its first
join), moves a task on, or leaves it alone. A verifier takes precedence over rejoining,
queueing a same-snapshot read, or telling either reason for a blocked same-snapshot join.

The copy's loop reads each task's join in the task list `finishAttested` left, and its row in the rows the moves
before it left. Both read what the input holds: the join readers read only ids, needs, lines, heads and whether steps
passed (`view`), which making a task done keeps, and a move writes rows of the task it moves only (`rowsOf_moveOn`).
The readers of the same-snapshot cases (`gateSnapshotSame`, `readStands`, the latest run) read besides only the
evidence, the generation and the runs, which the rounds keep (`gateSnapshotSame_finishAttested`,
`readStands_finishAttested`); whether the needs are done is read on the tasks the rounds leave (`finishedTasks`).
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

theorem attestationNamed_view {a b : List Task} (h : a.map view = b.map view) (e : Attestation) :
    attestationNamed a e = attestationNamed b e := by
  obtain ⟨hfound, hv⟩ := taskOf_view h e.attester
  obtain ⟨hid, hn, hline, -⟩ := view_eq hv
  apply attestationNamed_congr e hfound hid hline
  rw [implementationInputs_view h, implementationInputs_congr_needs hn]

theorem workInputs_view {a b : List Task} (h : a.map view = b.map view) (t : Task) :
    workInputs a t = workInputs b t := by
  unfold workInputs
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

theorem joinInputs_view {a b : List Task} (h : a.map view = b.map view) (t : Task) :
    joinInputs a t = joinInputs b t := by
  unfold joinInputs
  rw [workInputs_view h t]

theorem joinedCurrent_view {a b : List Task} (h : a.map view = b.map view) (t : Task) :
    joinedCurrent a t = joinedCurrent b t := by
  unfold joinedCurrent
  rw [workInputs_view h t]

theorem visitReads_of_view {a b : List Task} (h : a.map view = b.map view) («to» : String) :
    ∀ (fuel : Nat) (id : String) (seen : List String),
      visitReads a «to» fuel id seen = visitReads b «to» fuel id seen
  | 0, _, _ => rfl
  | fuel + 1, id, seen => by
    have ih := visitReads_of_view h «to» fuel
    obtain ⟨hok, hv⟩ := taskOf_view h id
    simp only [visitReads]
    generalize taskOf a id = p at hok hv
    generalize taskOf b id = q at hok hv
    obtain ⟨u, ok⟩ := p
    obtain ⟨v, ok'⟩ := q
    dsimp only at hok hv ⊢
    subst hok
    obtain ⟨-, hn, -⟩ := view_eq hv
    simp only [ih, hn]

theorem reads_of_view {a b : List Task} (h : a.map view = b.map view) («from» «to» : String) :
    reads a «from» «to» = reads b «from» «to» := by
  have hneeds : a.map (fun u => u.needs.length) = b.map (fun u => u.needs.length) := by
    have := congrArg (List.map (fun v : String × List String × List LineStep × String × String × Bool =>
      v.2.1.length)) h
    simpa [List.map_map, Function.comp_def, view] using this
  unfold reads
  rw [hneeds, visitReads_of_view h]

/-- The inputs a read of `t`'s head compares (`readInputs`) read of the tasks only their views, and the evidence. -/
theorem readInputs_of_view {a b : State} (hv : a.tasks.map view = b.tasks.map view) (he : a.evidence = b.evidence)
    (t : Task) : readInputs a t = readInputs b t := by
  have hJ : workInputs a.tasks t = workInputs b.tasks t := workInputs_view hv t
  have hI : implementationInputs a.tasks t = implementationInputs b.tasks t := implementationInputs_view hv t
  have hR : ∀ x y, reads a.tasks x y = reads b.tasks x y := reads_of_view hv
  have hok : ∀ id, (taskOf a.tasks id).2 = (taskOf b.tasks id).2 := fun id => (taskOf_view hv id).1
  have hph : ∀ id, (taskOf a.tasks id).1.passedHead = (taskOf b.tasks id).1.passedHead := fun id =>
    (view_eq (taskOf_view hv id).2).2.2.2.1
  have hN : neededAttestationHeads a t = neededAttestationHeads b t := by
    unfold neededAttestationHeads
    simp only [Id.run, hI, hR, hok, hph, he, attestationNamed_view hv]
  unfold readInputs
  rw [hJ, hN]

/-- Whether the snapshot `t`'s last join carried is the one its gate reads now (`gateSnapshotSame`) reads of the state
only the tasks' views, the evidence and the generation. -/
theorem gateSnapshotSame_of_view {a b : State} (hv : a.tasks.map view = b.tasks.map view)
    (he : a.evidence = b.evidence) (hg : a.generation = b.generation) (t : Task) :
    gateSnapshotSame a t = gateSnapshotSame b t := by
  unfold gateSnapshotSame
  rw [hg, readInputs_of_view hv he t]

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
              have current := __s;
              if (a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass &&
                  attestationNamed st.s.tasks a) = true then
                have updated := tellInputHead current t.id t.passedHead "passed" a.readHead;
                pure (ForInStep.yield updated)
              else pure (ForInStep.yield current)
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

theorem tells_inner (tasks : List Task) (t : Task) : ∀ (evs : List Attestation) (st : Stepping),
    (forIn (m := Id) evs st fun a r =>
      if (a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass && attestationNamed tasks a) = true then
        pure (ForInStep.yield (tellInputHead r t.id t.passedHead "passed" a.readHead))
      else pure (ForInStep.yield r)) =
    evs.foldl (fun st a =>
      if (a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass && attestationNamed tasks a) = true then
        tellInputHead st t.id t.passedHead "passed" a.readHead
      else st) st
  | [], _ => rfl
  | a :: evs, st => by
    simp only [List.forIn_cons, List.foldl_cons]
    split <;> exact tells_inner tasks t evs _

theorem tells_outer (tasks : List Task) (evs : List Attestation) : ∀ (L : List Task) (st : Stepping),
    (forIn (m := Id) L st fun t r =>
      if (!implements t || !stepsPassed t) = true then pure (ForInStep.yield r)
      else do
        let r ← forIn evs r fun a r =>
          if (a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass &&
              attestationNamed tasks a) = true then
            pure (ForInStep.yield (tellInputHead r t.id t.passedHead "passed" a.readHead))
          else pure (ForInStep.yield r)
        pure (ForInStep.yield r)) =
    L.foldl (fun st t =>
      if (!implements t || !stepsPassed t) = true then st
      else evs.foldl (fun st a =>
        if (a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass &&
            attestationNamed tasks a) = true then
          tellInputHead st t.id t.passedHead "passed" a.readHead
        else st) st) st
  | [], _ => rfl
  | t :: L, st => by
    simp only [List.forIn_cons, List.foldl_cons]
    split
    · exact tells_outer tasks evs L _
    · rw [← tells_inner tasks t evs st]
      exact tells_outer tasks evs L _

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

/-! ## The rows of another task -/

theorem rowOf_filter (id : String) (p : Int64) (r : String) : ∀ rows : List Row,
    rowOf rows id p r = rowOf (rows.filter (·.task == id)) id p r
  | [] => rfl
  | x :: rows => by
    rw [rowOf_cons, List.filter_cons]
    by_cases hx : x.task = id
    · simp only [hx, beq_self_eq_true, ↓reduceIte, rowOf_cons, Bool.true_and]
      split
      · rfl
      · exact rowOf_filter id p r rows
    · have : (x.task == id) = false := by simpa using hx
      simp only [this, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
      exact rowOf_filter id p r rows

theorem filter_set_of_false {α : Type} (p : α → Bool) {v : α} (hv : p v = false) :
    ∀ (l : List α) (i : Nat), (∀ h : i < l.length, p l[i] = false) → (l.set i v).filter p = l.filter p
  | [], _, _ => rfl
  | a :: l, 0, h => by
    have ha : p a = false := h (by simp)
    simp [List.filter_cons, ha, hv]
  | a :: l, i + 1, h => by
    simp only [List.set_cons_succ, List.filter_cons]
    rw [filter_set_of_false p hv l i fun hi => h (by simp; omega)]

theorem filter_putRow_ne {rows : List Row} {row : Row} {id : String} (h : row.task ≠ id) :
    (putRow rows row).filter (·.task == id) = rows.filter (·.task == id) := by
  have hrow : (row.task == id) = false := by simpa using h
  unfold putRow put
  have hf := @binarySearchFunc_found _ _ _ rows row
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role))
  generalize binarySearchFunc rows row
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role)) = q at hf
  obtain ⟨i, found⟩ := q
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.filter_append, List.filter_cons, hrow]
    rw [← List.filter_append, List.take_append_drop]
  · obtain ⟨hi, hc⟩ := hf rfl
    simp only [↓reduceIte]
    refine filter_set_of_false (fun x : Row => x.task == id) hrow rows i fun hi' => ?_
    have hk := (rowOrder_eq hc).1
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi', Option.getD_some] at hk
    simpa [hk] using hrow

theorem rowOf_putRow_ne {rows : List Row} {row : Row} {id : String} (h : row.task ≠ id) (p : Int64) (r : String) :
    rowOf (putRow rows row) id p r = rowOf rows id p r := by
  rw [rowOf_filter, filter_putRow_ne h, ← rowOf_filter]

theorem enteredRow_task (s : State) (t : Task) (step : LineStep) : (enteredRow s t step).1.task = t.id := by
  have hk := @rowOf_key s.rows t.id t.«at» step.role
  unfold enteredRow
  generalize rowOf s.rows t.id t.«at» step.role = p at hk
  obtain ⟨found, kept⟩ := p
  dsimp only at hk ⊢
  have hbind : ∀ (x : Id ReviewRead) (f : ReviewRead → Id (Row × Bool)), (x >>= f) = f x := fun _ _ => rfl
  cases kept
  all_goals
    simp only [Bool.false_eq_true, ↓reduceIte, Id.run_bind, Id.run_pure, hbind]
    repeat' split
    all_goals first | rfl | exact (hk rfl).1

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

theorem by_prop {P Q R G : Prop} (h1 : P → Q) (h2 : ¬ P → R) (hq : Q → G) (hr : R → G) : G :=
  (Classical.em P).elim (fun p => hq (h1 p)) (fun p => hr (h2 p))

theorem by_bool {b : Bool} {Q R G : Prop} (h1 : b = true → Q) (h2 : b = false → R) (hq : Q → G) (hr : R → G) :
    G := by
  cases b
  · exact hr (h2 rfl)
  · exact hq (h1 rfl)

/-- An entry writes rows of the entered task only: none, or one row of its id put. -/
theorem entry_rows {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) :
    s'.rows = B.s.rows ∨ ∃ row : Row, row.task = T'.id ∧ s'.rows = putRow B.s.rows row := by
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → s'.rows = next.rows := by
    intro next last ra pre suf ho
    rw [ho.1]
  have hput : ∀ (W : State) (step : LineStep),
      (if (enteredRow W T' step).2 = true then putRow B.s.rows (enteredRow W T' step).1 else B.s.rows) = B.s.rows ∨
      ∃ row : Row, row.task = T'.id ∧
        (if (enteredRow W T' step).2 = true then putRow B.s.rows (enteredRow W T' step).1 else B.s.rows) =
          putRow B.s.rows row := by
    intro W step
    split
    · exact Or.inr ⟨_, enteredRow_task W T' step, rfl⟩
    · exact Or.inl rfl
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  have fin : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs →
      (next.rows = B.s.rows ∨ ∃ row : Row, row.task = T'.id ∧ next.rows = putRow B.s.rows row) →
      s'.rows = B.s.rows ∨ ∃ row : Row, row.task = T'.id ∧ s'.rows = putRow B.s.rows row := by
    intro next last ra pre suf ho hn
    rw [hout ho]
    exact hn
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact fin (h3 hh hc ha) (Or.inl rfl)
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => fin ho (hput _ _)) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => fin ho (hput _ _)) (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => fin ho (hput _ _)) (fun ho => fin ho (hput _ _))
    · exact fin (h2 hh hc) (Or.inl rfl)
  · exact fin (h1 hh) (Or.inl rfl)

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

/-- A move on of task `j` keeps every other task's rows. -/
theorem rowsOf_moveOn (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) {id : String}
    (hid : (st.s.tasks.getD j default).id ≠ id) : RowsOf id st (moveOn st j c n w) := by
  obtain ⟨hF, -⟩ := passAttested_frame st j
  have hR := passAttested_rows st j
  unfold moveOn
  dsimp only [Id.run, pure, bind]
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
      refine (RowsOf.of_eq hR2).trans ?_
      show RowsOf id st2 (emit (enter { st2 with s.tasks := st2.s.tasks.set j { T with «at» := T.«at» + 1 } }
        { T with «at» := T.«at» + 1 } false c "" n) _).2
      refine (fun p r => ?_)
      show rowOf (enter { st2 with s.tasks := st2.s.tasks.set j { T with «at» := T.«at» + 1 } }
        { T with «at» := T.«at» + 1 } false c "" n).s.rows id p r = rowOf st2.s.rows id p r
      rcases entry_rows hE with h | ⟨row, hrow, h⟩
      · rw [h]
      · rw [h, rowOf_putRow_ne (by rw [hrow]; show T.id ≠ id; rw [hid1]; exact hid)]
  · simp only [↓reduceIte]
    split
    · exact RowsOf.of_eq hR
    · exact RowsOf.of_eq hR

/-- A map of the rows that keeps each row's key and leaves each row of task `id` as it is leaves the row of `id` that
`rowOf` finds. -/
theorem rowOf_map_fix (f : Row → Row) (hkey : ∀ r, (f r).task = r.task ∧ (f r).place = r.place ∧ (f r).role = r.role)
    {id : String} (hfix : ∀ r : Row, r.task = id → f r = r) (p : Int64) (role : String) :
    ∀ rows : List Row, rowOf (rows.map f) id p role = rowOf rows id p role
  | [] => rfl
  | x :: rows => by
    rw [List.map_cons, rowOf_cons, rowOf_cons]
    obtain ⟨h1, h2, h3⟩ := hkey x
    rw [h1, h2, h3, rowOf_map_fix f hkey hfix p role rows]
    split
    · rename_i hc
      have hx : x.task = id := by simp only [Bool.and_eq_true, beq_iff_eq] at hc; exact hc.1.1
      rw [hfix x hx]
    · rfl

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

/-- A move on of a task waiting for its attestation is held at the merge's gate, still waiting, or ends its step. -/
theorem moveOn_ends (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < st.s.tasks.length) (hw : (st.s.tasks.getD j default).wait = WaitAttestation) :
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

/-- A move on the gate lets through is a `MovesFrom` of the stepping the pass leaves, on a plan that attests as that
stepping does. -/
theorem moveOn_moves (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord) {s : State}
    (hsB : (passAttested x j).2.s.attests = s.attests) (hj : j < x.s.tasks.length)
    (hN : (x.s.tasks.map (·.id)).Nodup) (h : (passAttested x j).1 = false) :
    MovesFrom s (passAttested x j).2 j c n w (moveOn x j c n w).s (moveOn x j c n w).effects := by
  have hm := moveOn_through (c := c) (n := n) (w := w) h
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

theorem keeps4_evidence {a b : State} (h : Keeps4 a b) : b.evidence = a.evidence := by rw [h]

theorem keeps4_generation {a b : State} (h : Keeps4 a b) : b.generation = a.generation := by rw [h]

/-- The settle's loop reads whether a task's gate snapshot is the same (`gateSnapshotSame`) on the state the rounds
leave (`settled`) as on its input: the rounds keep the tasks' views, the evidence and the generation. -/
theorem gateSnapshotSame_finishAttested (st : Stepping) (t : Task) :
    gateSnapshotSame (finishAttested st).s t = gateSnapshotSame st.s t :=
  gateSnapshotSame_of_view (finishAttested_rows_view st).2 (keeps4_evidence (roundsFrame_finishAttested st).1)
    (keeps4_generation (roundsFrame_finishAttested st).1) t

/-- The settle's loop reads whether a read of a task's head stands (`readStands`) on the state the rounds leave as on
its input: `readStands` reads of the state only `readInputs`, which reads the tasks' views and the evidence. -/
theorem readStands_finishAttested (st : Stepping) (t : Task) :
    readStands (finishAttested st).s t = readStands st.s t := by
  unfold readStands
  rw [readInputs_of_view (finishAttested_rows_view st).2 (keeps4_evidence (roundsFrame_finishAttested st).1) t]

/-- The settle's loop reads whether a task's pass went stale (`passMoved`) on the state the rounds leave as on its
input: `passMoved` reads of the state only `readStands` (`readStands_finishAttested`). -/
theorem passMoved_finishAttested (st : Stepping) (t : Task) :
    passMoved (finishAttested st).s t = passMoved st.s t := by
  unfold passMoved
  rw [readStands_finishAttested]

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
    (h : (passAttested x j).1 = false) : (moveOn x j c n w).«at» = (passAttested x j).2.«at» := by
  rw [moveOn_through h]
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
  have hP := passAttested_attests st j
  unfold moveOn
  dsimp only [Id.run, pure, bind]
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

/-- The read the settle queues for a task keeps whether the plan attests. -/
theorem attests_queue (x : Stepping) (s : State) (T : Task) :
    (queueAttestationRead x s T).s.attests = x.s.attests := by
  rcases queue_state x s T with h | h <;> rw [h]

/-- The notice of work a blocked join lacks (`tellGateWorkStalled`) keeps whether the plan attests. -/
theorem attests_tellWork (x : Stepping) (T : Task) : (tellGateWorkStalled x T).s.attests = x.s.attests := by
  unfold tellGateWorkStalled tellGateNotice
  dsimp only [Id.run, pure, bind]
  split <;> rfl

/-- The notice of work a blocked join lacks keeps the rows. -/
theorem rows_tellWork (x : Stepping) (T : Task) : (tellGateWorkStalled x T).s.rows = x.s.rows := by
  unfold tellGateWorkStalled tellGateNotice
  dsimp only [Id.run, pure, bind]
  split <;> rfl

/-- The notice of work a blocked join lacks moves no task: it writes a told record and adds an effect at most. -/
theorem same_tellWork (x : Stepping) (T : Task) : SettleFrame.Same x (tellGateWorkStalled x T) := by
  unfold tellGateWorkStalled tellGateNotice
  dsimp only [Id.run, pure, bind]
  split
  · exact SettleFrame.Same.refl _
  · exact SettleFrame.Same.trans ⟨rfl, rfl, rfl, [], by simp⟩ (SettleFrame.same_emit _ _)

/-- The notice of work a blocked join lacks only adds effects; where `x` does not hold its told record (`stallTold`),
one of them is the architect's notice naming the work the head does not contain (`gateWorkStalledNotice`, read on
`x`). -/
theorem tellWork_effects (x : Stepping) (T : Task) :
    ∃ e, (tellGateWorkStalled x T).effects = x.effects ++ e ∧
      (x.s.told.contains (stallTold x.s T) = false →
        ∃ f ∈ e, f.kind = EffectNotice ∧ f.notice = gateWorkStalledNotice x.s T) := by
  unfold tellGateWorkStalled tellGateNotice
  dsimp only [Id.run, pure, bind]
  split
  · rename_i hc
    exact ⟨[], by simp, fun h => absurd (h.symm.trans hc) Bool.false_ne_true⟩
  · exact ⟨[_], rfl, fun _ => ⟨_, List.mem_singleton_self _, rfl, rfl⟩⟩

/-- The notice of a stall at the merge's gate (`tellGateStalled`) keeps whether the plan attests. -/
theorem attests_tellGate (x : Stepping) (T : Task) : (tellGateStalled x T).s.attests = x.s.attests := by
  unfold tellGateStalled tellGateNotice
  dsimp only [Id.run, pure, bind]
  split <;> rfl

/-- The notice of a stall at the merge's gate keeps the rows. -/
theorem rows_tellGate (x : Stepping) (T : Task) : (tellGateStalled x T).s.rows = x.s.rows := by
  unfold tellGateStalled tellGateNotice
  dsimp only [Id.run, pure, bind]
  split <;> rfl

/-- The notice of a stall at the merge's gate moves no task: it writes a told record and adds an effect at most. -/
theorem same_tellGate (x : Stepping) (T : Task) : SettleFrame.Same x (tellGateStalled x T) := by
  unfold tellGateStalled tellGateNotice
  dsimp only [Id.run, pure, bind]
  split
  · exact SettleFrame.Same.refl _
  · exact SettleFrame.Same.trans ⟨rfl, rfl, rfl, [], by simp⟩ (SettleFrame.same_emit _ _)

/-- The notice of a stall at the merge's gate only adds effects; where `x` does not hold its told record
(`stallTold`), one of them is the architect's notice of the stall (`gateStalledNotice`, read on `x`). -/
theorem tellGate_effects (x : Stepping) (T : Task) :
    ∃ e, (tellGateStalled x T).effects = x.effects ++ e ∧
      (x.s.told.contains (stallTold x.s T) = false →
        ∃ f ∈ e, f.kind = EffectNotice ∧ f.notice = gateStalledNotice x.s T) := by
  unfold tellGateStalled tellGateNotice
  dsimp only [Id.run, pure, bind]
  split
  · rename_i hc
    exact ⟨[], by simp, fun h => absurd (h.symm.trans hc) Bool.false_ne_true⟩
  · exact ⟨[_], rfl, fun _ => ⟨_, List.mem_singleton_self _, rfl, rfl⟩⟩

/-- The Bool `queueAttestationReadAtRun` answers is whether a run of the task stands at its place: true where the read
is emitted or asked already. -/
theorem atRun_snd (x : Stepping) (s : State) (T : Task) :
    (queueAttestationReadAtRun x s T).2 = (latestRunAt s.runs T.id T.«at»).2 := by
  unfold queueAttestationReadAtRun
  generalize latestRunAt s.runs T.id T.«at» = p
  obtain ⟨run, ok⟩ := p
  cases ok
  · rfl
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    split <;> rfl

/-- Where the task's needs are done and no read of its head stands, `queueAttestationReadAtRun`'s stepping is
`queueAttestationRead`'s: the copy's settle calls the helper only on that path (`Step.lean:544-549`). -/
theorem atRun_fst (x : Stepping) (s : State) (T : Task) (h1 : inputsDone s.tasks T = true)
    (h2 : readStands s T = false) : (queueAttestationReadAtRun x s T).1 = queueAttestationRead x s T := by
  have hc : (!inputsDone s.tasks T || readStands s T) = false := by
    simp only [h1, h2, Bool.not_true, Bool.or_self]
  unfold queueAttestationRead queueAttestationReadAtRun
  simp only [hc, Bool.false_eq_true, ↓reduceIte]
  generalize latestRunAt s.runs T.id T.«at» = p
  obtain ⟨run, ok⟩ := p
  cases ok
  · rfl
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    split <;> rfl

/-- `queueAttestationReadAtRun`'s stepping keeps whether the plan attests. -/
theorem attests_atRun (x : Stepping) (s : State) (T : Task) :
    (queueAttestationReadAtRun x s T).1.s.attests = x.s.attests := by
  unfold queueAttestationReadAtRun
  generalize latestRunAt s.runs T.id T.«at» = p
  obtain ⟨run, ok⟩ := p
  cases ok
  · rfl
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    split <;> rfl

/-- `queueAttestationReadAtRun`'s stepping only adds effects. -/
theorem grows_atRun (x : Stepping) (s : State) (T : Task) : Grows x (queueAttestationReadAtRun x s T).1 := by
  unfold queueAttestationReadAtRun
  generalize latestRunAt s.runs T.id T.«at» = p
  obtain ⟨run, ok⟩ := p
  cases ok
  · exact Grows.refl _
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    split
    · exact Grows.refl _
    · exact grows_emit _ _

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
    | exact attests_queue _ _ _
    | exact attests_atRun _ _ _
    | exact attests_tellGate _ _
    | exact attests_tellWork _ _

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

/-! ## The ancestry read a step asks -/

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

/-! ## The rule -/

/-- doc.go lines 551-561 for the task `T` at index `k` of `st`, its move read on the stepping `X` its settle reached it
with: `T` is the task there, its pass is recorded (`passedFrom X k`: where the merge's gate is read, the gate read on
`X`; then `T`'s wait left; as `AttestFrame` keeps the rest), and from there `T` moves on on `st`'s plan (`MovesFrom`),
carrying its row's report, the phase-finished notice and its run as the step it left reads them; the settle's effects
`outEffs` go on from the move's, and its task `outT` is the moved task, or that task made done from passed. -/
def MovedOn (st : Stepping) (k : Nat) (outT : Task) (outEffs : List Effect) : Prop :=
  let X := settleAt st k
  let T := st.s.tasks.getD k default
  let step := (stepAt T T.«at»).1
  let ending := endingOf X.s T step.phase (stepRow st.s T) (entryRun X.s.runs T.id T.«at» step.role).1
  let B := passedFrom X k
  ∃ s' effs, X.s.tasks.getD k default = T ∧ AttestFrame X B ∧ B.s.tasks.getD k default = { T with wait := "" } ∧
    MovesFrom st.s B k (rowHandoff step.phase (stepRow st.s T)) ending.1 ending.2 s' effs ∧
    (∃ l, outEffs = effs ++ l) ∧ DoneOrSame (s'.tasks.getD k default) outT

/-- A same-snapshot alternative runs only without a verifier at the task's turn. -/
def GateOutcome (st : Stepping) (k : Nat) (T outT : Task) (normal : Prop) : Prop :=
  (aTaskVerifies (settleAt st k).s.tasks = false → normal) ∧
  (aTaskVerifies (settleAt st k).s.tasks = true →
    ((stepAt T (firstAttesting T)).2 = true → DoneOrSame (verifyingHeld T) outT) ∧
    ((stepAt T (firstAttesting T)).2 = false → outT = T))

/-- The task and effects that remain after processing task `k`. -/
def Good (st : Stepping) (k : Nat) (x : Stepping) : Prop :=
  (Rejoins st.s (st.s.tasks.getD k default) →
    (stepAt (st.s.tasks.getD k default) (firstAttesting (st.s.tasks.getD k default))).2 = true →
    (aTaskVerifies (settleAt st k).s.tasks = false →
      x.s.tasks.getD k default = Rejoined (st.s.tasks.getD k default) ∧
        ∃ l, x.effects = st.effects ++ l ∧ AsksJoin (st.s.tasks.getD k default) l) ∧
    (aTaskVerifies (settleAt st k).s.tasks = true →
      DoneOrSame (verifyingHeld (st.s.tasks.getD k default)) (x.s.tasks.getD k default))) ∧
  (MovesOn st.s (st.s.tasks.getD k default) →
    ((¬ GateRead (st.s.tasks.getD k default) ∨ GateOpensAt (settleAt st k) k) →
      (∃ l, x.effects = st.effects ++ l ∧ EndsStep st.s (st.s.tasks.getD k default) l) ∧
      MovedOn st k (x.s.tasks.getD k default) x.effects) ∧
    (GateRead (st.s.tasks.getD k default) → ¬ GateOpensAt (settleAt st k) k →
      (x.s.tasks.getD k default).wait = WaitAttestation ∧ (x.s.tasks.getD k default).state ≠ TaskPassed)) ∧
  let T := st.s.tasks.getD k default
  let X := settleAt st k
  let outT := x.s.tasks.getD k default
  (QueuesRead st.s T → GateOutcome st k T outT
    (outT = T ∧ AsksRead (roundsWritten (st.s.tasks.length + 1) st).s T x.effects)) ∧
  (TellsWorkStalled st.s T → GateOutcome st k T outT
    (outT = T ∧ ∃ l, x.effects = st.effects ++ l ∧
      (X.s.told.contains (stallTold X.s T) = false →
        ∃ f ∈ l, f.kind = EffectNotice ∧ f.notice = gateWorkStalledNotice X.s T))) ∧
  (TellsUnreadStalled st.s T → GateOutcome st k T outT
    (outT = T ∧ ∃ l, x.effects = st.effects ++ l ∧
      (X.s.told.contains (stallTold X.s T) = false →
        ∃ f ∈ l, f.kind = EffectNotice ∧ f.notice = gateStalledNotice X.s T)))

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
  have unchanged : ∀ {T : Task}, T.state = TaskRunning → x.s.tasks.getD k default = T →
      y.s.tasks.getD k default = T := fun hr hx =>
    (hdk.of_ne (by rw [hx, hr]; exact running_ne_passed')).trans hx
  have lift : ∀ {T : Task} {P Q : Prop}, T.state = TaskRunning → (P → Q) →
      GateOutcome st k T (x.s.tasks.getD k default) P →
      GateOutcome st k T (y.s.tasks.getD k default) Q :=
    fun hr f h => ⟨fun hv => f (h.1 hv), fun hv =>
      ⟨fun hok => ((h.2 hv).1 hok).trans hdk, fun hok => unchanged hr ((h.2 hv).2 hok)⟩⟩
  refine ⟨fun c1 c2 => ⟨fun c3 => ?_, fun c3 => ((h.1 c1 c2).2 c3).trans hdk⟩,
    fun c => ⟨fun g => ?_, fun g1 g2 => ?_⟩, fun c => ?_, fun c => ?_, fun c => ?_⟩
  · obtain ⟨hx, l, hl, hj⟩ := (h.1 c1 c2).1 c3
    refine ⟨?_, l ++ l', by rw [hl', hl, List.append_assoc], ?_⟩
    · rw [← hx]; exact (hdk.of_ne (by rw [hx]; exact running_ne_passed')).symm ▸ rfl
    · obtain ⟨f, hf, hfj⟩ := hj
      exact ⟨f, List.mem_append_left _ hf, hfj⟩
  · obtain ⟨⟨l, hl, f, hf, hfj⟩, hm⟩ := (h.2.1 c).1 g
    exact ⟨⟨l ++ l', by rw [hl', hl, List.append_assoc], f, List.mem_append_left _ hf, hfj⟩,
      hm.frame hdk ⟨l', hl'⟩⟩
  · obtain ⟨hw, hs⟩ := (h.2.1 c).2 g1 g2
    have hy := hdk.of_ne hs
    exact ⟨by rw [hy]; exact hw, by rw [hy]; exact hs⟩
  · exact lift c.2.1.1 (fun ⟨hx, hr⟩ => ⟨unchanged c.2.1.1 hx, hr.grow ⟨l', hl'⟩⟩) (h.2.2.1 c)
  · refine lift c.2.1.1 (fun ⟨hx, l, hl, hn⟩ => ?_) (h.2.2.2.1 c)
    refine ⟨unchanged c.2.1.1 hx, l ++ l', by rw [hl', hl, List.append_assoc], fun ht => ?_⟩
    obtain ⟨f, hf, hfk⟩ := hn ht
    exact ⟨f, List.mem_append_left _ hf, hfk⟩
  · refine lift c.2.1.1 (fun ⟨hx, l, hl, hn⟩ => ?_) (h.2.2.2.2 c)
    refine ⟨unchanged c.2.1.1 hx, l ++ l', by rw [hl', hl, List.append_assoc], fun ht => ?_⟩
    obtain ⟨f, hf, hfk⟩ := hn ht
    exact ⟨f, List.mem_append_left _ hf, hfk⟩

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
          { T with «at» := firstAttesting T, state := TaskRunning, wait := WaitJoin, pass := T.pass + 1,
                   joinAttempt := T.joinAttempt + 1 } }
      { T with «at» := firstAttesting T, state := TaskRunning, wait := WaitJoin, pass := T.pass + 1,
               joinAttempt := T.joinAttempt + 1 } (firstAttesting T) step)
      (by rw [clearRejoinedRound_eq, mootOwed_eq]; exact ⟨_, rfl⟩) _
    exact ⟨l, hl', _, hf, rfl, rfl, rfl, rfl⟩

/-- doc.go lines 654-656, the rejoin of the task at index `k` from the stepping `X`: each task owed for it mooted as
entry superseded; then it is back at its first attesting place, running, waiting for its join, its Pass and
JoinAttempt raised; that place's round is cleared as an entry clears it, each row of its role there keeping of its
report the completion's time and verdict alone (`rejoinedRow`), and at a reviewer's step no linked pull request keeping
a decision; then its join is asked with the current gate snapshot where needed. A carried join
keeps the start its row holds. While a task verifies, the rejoin records a wait instead. -/
def rejoinedFrom (X : Stepping) (k : Nat) (carried : Bool := false) : Stepping :=
  if aTaskVerifies X.s.tasks then waitVerifying X k else
  let T := X.s.tasks.getD k default
  let owedT := X.s.owed.filter fun o => o.task == T.id
  let L := lastAfter X.s.lastEffect owedT
  let step := (stepAt T (firstAttesting T)).1
  let hasGate := gateReadLacksHead X.s T || (T.gateSnapshot.present && T.gateSnapshot.head != "")
  { s := { X.s with
      tasks := X.s.tasks.set k (Rejoined T), owed := X.s.owed.filter (fun o => !(o.task == T.id)), lastEffect := L + 1,
      rows := X.s.rows.map (fun row => if row.task == T.id && row.place == firstAttesting T && row.role == step.role
        then rejoinedRow row else row),
      linked := if step.role == Reviewer then withoutLinkedDecisions X.s.linked else X.s.linked },
    effects := X.effects ++ emitted (mootOf X.s.issue Core.EntrySuperseded) X.s.lastEffect owedT ++
      [{ (default : Effect) with
          id := L + 1, kind := EffectJoin,
          join := { task := T.id, attempt := T.joinAttempt + 1, role := step.role, place := firstAttesting T,
                    phase := step.phase, «from» := if carried then "" else standing T,
                    reason := if carried then "" else if hasGate then gateRejoinReason X.s T else rejoinReason,
                    carried, snapshot := if hasGate then (gateSnapshot X.s T).gateSnapshot else default } }],
    «at» := X.«at» }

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
      clearRejoinedRound_eq, List.append_assoc, List.singleton_append]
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

private def SettleInert (T : Task) : Prop :=
  T.state = TaskVerifying ∨ (T.state = TaskRunning ∧ T.wait = WaitVerifying)

private theorem settleInert_not_passed {T : Task} (h : SettleInert T) : T.state ≠ TaskPassed := by
  rcases h with hv | ⟨hr, -⟩
  · rw [hv]; decide
  · rw [hr]; decide

private theorem settleBody_inert (s : State) (T : Task) (x : Stepping) (h : SettleInert T) :
    settleBody s T x = ForInStep.yield x := by
  have hvp : (TaskVerifying == TaskPassed) = false := by decide
  have hvr : (TaskVerifying == TaskRunning) = false := by decide
  have hrp : (TaskRunning == TaskPassed) = false := by decide
  have hv0 : (WaitVerifying == "") = false := by decide
  have hva : (WaitVerifying != WaitAttestation) = true := by decide
  have hnvr : (TaskVerifying != TaskRunning) = true := by decide
  unfold settleBody
  dsimp only [Id.run, pure, bind]
  rcases h with hv | ⟨hr, hw⟩
  · simp [hv, hvp, hvr, hnvr]
  · simp [hr, hw, hrp, hv0, hva]

private theorem same_atRun (x : Stepping) (s : State) (T : Task) :
    SettleFrame.Same x (queueAttestationReadAtRun x s T).1 := by
  unfold queueAttestationReadAtRun
  dsimp only
  repeat' split
  all_goals first | exact SettleFrame.Same.refl _ | exact SettleFrame.same_emit _ _

-- The old `split` simplifies the whole body of `settleBody` at each split, and an alternative tried at default
-- transparency compares whole steppings: together past the heartbeats. The new `split` reduces only the `if` it splits,
-- and every alternative but the move on is tried at reducible transparency.
set_option backward.split false in
private theorem settleAt_frame_upto (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    ∀ k ≤ (finishAttested st).s.tasks.length, Inv st (finishAttested st).s.tasks k (settleAt st k) ∧
      ∀ j, SettleInert (st.s.tasks.getD j default) →
        (settleAt st k).s.tasks.getD j default = st.s.tasks.getD j default := by
  have hW := whole_finishAttested st
  intro k
  induction k with
  | zero =>
    intro _
    change Inv st (finishAttested st).s.tasks 0 (finishAttested st) ∧ _
    refine ⟨?_, fun j hj => (hW.2 j).of_ne (settleInert_not_passed hj)⟩
    obtain ⟨⟨ha, hm, hid, l, hl⟩, hd⟩ := hW
    refine ⟨⟨ha, hm, hid, l, hl, fun j => ?_⟩, fun j _ => DoneOrSame.refl _⟩
    rcases hd j with h | ⟨hp, h⟩
    · exact Or.inl h
    · exact Or.inr (Or.inl ⟨hp, h⟩)
  | succ n ih =>
    intro hn
    obtain ⟨hI, hJ⟩ := ih (by omega)
    let x := settleAt st n
    let F := (finishAttested st).s
    let T := F.tasks.getD n default
    have hnf : n < F.tasks.length := by dsimp [F]; omega
    rw [settleAt_succ st hnf]
    change Inv st F.tasks (n + 1) (settleStep F T x) ∧
      ∀ j, SettleInert (st.s.tasks.getD j default) →
        (settleStep F T x).s.tasks.getD j default = st.s.tasks.getD j default
    have hxl : n < x.s.tasks.length := by
      change n < (settleAt st n).s.tasks.length
      rw [length_of_ids hI.1.2.2.1, ← length_of_ids hW.1.2.2.1]; exact hnf
    have hxN : (x.s.tasks.map (·.id)).Nodup := by
      change ((settleAt st n).s.tasks.map (·.id)).Nodup
      rw [hI.1.2.2.1]; exact hN
    have hti : taskIndex x.s.tasks T.id = (n, true) := by
      change taskIndex (settleAt st n).s.tasks ((finishAttested st).s.tasks.getD n default).id = _
      rw [← getD_id (hI.1.2.2.1.trans hW.1.2.2.1.symm) n]
      exact taskIndex_nodup hxN hxl
    generalize hy : settleStep F T x = y
    have hy' : settleBody F T x = ForInStep.yield y := (settleBody_yield _ _ _).trans (congrArg _ hy)
    have preserve : Frame n x y → ∀ j, SettleInert (st.s.tasks.getD j default) →
        y.s.tasks.getD j default = st.s.tasks.getD j default := by
      intro hf j hj
      by_cases e : j = n
      · subst j
        have hT : T = st.s.tasks.getD n default := (hW.2 n).of_ne (settleInert_not_passed hj)
        have he := settleBody_inert F T x (hT.symm ▸ hj)
        have hxy := ForInStep.yield.inj (hy'.symm.trans he)
        rw [hxy]; exact hJ n hj
      · exact ((hf.2 j e).of_ne (by rw [hJ j hj]; exact settleInert_not_passed hj)).trans (hJ j hj)
    -- Each outcome the body can yield, closed once at default transparency; the branches below pick, at reducible
    -- transparency, the one whose stepping their equation names.
    have hskip (h : x = y) : Inv st F.tasks (n + 1) y ∧ ∀ j, SettleInert (st.s.tasks.getD j default) →
        y.s.tasks.getD j default = st.s.tasks.getD j default := by
      subst h
      exact ⟨hI.skip, hJ⟩
    have hrej (c : Bool) (h : rejoinAttester x n c = y) : Inv st F.tasks (n + 1) y ∧
        ∀ j, SettleInert (st.s.tasks.getD j default) → y.s.tasks.getD j default = st.s.tasks.getD j default := by
      subst h
      exact ⟨rejoin_step hI (fun _ _ _ _ => hW.2 n), preserve (rejoin_frame x n c).1⟩
    have hqueue (h : (queueAttestationReadAtRun x F T).1 = y) : Inv st F.tasks (n + 1) y ∧
        ∀ j, SettleInert (st.s.tasks.getD j default) → y.s.tasks.getD j default = st.s.tasks.getD j default := by
      subst h
      exact ⟨hI.same_step (same_atRun x F T), preserve ((same_atRun x F T).whole.frame n)⟩
    have hgate (h : tellGateStalled x T = y) : Inv st F.tasks (n + 1) y ∧
        ∀ j, SettleInert (st.s.tasks.getD j default) → y.s.tasks.getD j default = st.s.tasks.getD j default := by
      subst h
      exact ⟨hI.same_step (same_tellGate x T), preserve ((same_tellGate x T).whole.frame n)⟩
    have hwork (h : tellGateWorkStalled x T = y) : Inv st F.tasks (n + 1) y ∧
        ∀ j, SettleInert (st.s.tasks.getD j default) → y.s.tasks.getD j default = st.s.tasks.getD j default := by
      subst h
      exact ⟨hI.same_step (same_tellWork x T), preserve ((same_tellWork x T).whole.frame n)⟩
    unfold settleBody at hy'
    dsimp only [Id.run, pure, bind] at hy'
    rw [hti] at hy'
    dsimp only at hy'
    split at hy'
    · injection hy' with h; subst h
      exact ⟨rejoin_step hI (fun _ _ _ _ => hW.2 n), preserve (rejoin_frame x n false).1⟩
    split at hy'
    · injection hy' with h; subst h
      exact ⟨hI.skip, hJ⟩
    rename_i hB
    obtain ⟨hr, hw⟩ := guard_bools hB
    repeat' split at hy'
    all_goals injection hy' with h
    all_goals first
      | with_reducible exact hskip h
      | with_reducible exact hrej _ h
      | with_reducible exact hqueue h
      | with_reducible exact hgate h
      | with_reducible exact hwork h
      | (subst h
         exact ⟨move_step hI hW.2 hxl hxN hr hw _ _ _ (endingOf_task _ _ _ _ _),
           preserve (moveOn_frame x n _ _ _ hxl hxN).1⟩)

private theorem settleAt_clamp (st : Stepping) (k : Nat) :
    settleAt st k = settleAt st (min k (finishAttested st).s.tasks.length) := by
  by_cases hk : k ≤ (finishAttested st).s.tasks.length
  · rw [Nat.min_eq_left hk]
  · rw [Nat.min_eq_right (by omega)]
    unfold settleAt
    rw [List.take_of_length_le (by omega), List.take_length]

/-- A settle prefix preserves task ids, including while it handles gate reads and notices. -/
theorem settleAt_ids (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (k : Nat) :
    (settleAt st k).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  rw [settleAt_clamp st k]
  exact (settleAt_frame_upto st hN _ (Nat.min_le_right _ _)).1.1.2.2.1

/-- A task already verifying stays exactly as it is through every prefix of a pass. -/
theorem settleAt_verifying (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (k : Nat) {j : Nat}
    (hv : (st.s.tasks.getD j default).state = TaskVerifying) :
    (settleAt st k).s.tasks.getD j default = st.s.tasks.getD j default := by
  rw [settleAt_clamp st k]
  exact (settleAt_frame_upto st hN _ (Nat.min_le_right _ _)).2 j (Or.inl hv)

/-- A verifier already present at the start still takes precedence at any later task's turn. -/
theorem settleAt_aTaskVerifies (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (k : Nat)
    (hv : aTaskVerifies st.s.tasks = true) : aTaskVerifies (settleAt st k).s.tasks = true := by
  obtain ⟨T, ht, hstate⟩ := List.any_eq_true.mp hv
  obtain ⟨j, hj, hjT⟩ := List.getElem_of_mem ht
  have hjget : st.s.tasks.getD j default = T := by simp [List.getD_eq_getElem?_getD, hj, hjT]
  have h := settleAt_verifying st hN k (j := j) (by rw [hjget]; exact beq_iff_eq.mp hstate)
  have hj' : j < (settleAt st k).s.tasks.length := by
    rw [length_of_ids (settleAt_ids st hN k)]; exact hj
  have hget : (settleAt st k).s.tasks[j] = T := by
    simpa only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj', Option.getD_some] using h.trans hjget
  exact List.any_eq_true.mpr ⟨T, hget ▸ List.getElem_mem hj', hstate⟩

private theorem settlePass_inert (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) {j : Nat}
    (hj : SettleInert (st.s.tasks.getD j default)) :
    (settlePass st).s.tasks.getD j default = st.s.tasks.getD j default := by
  rw [settlePass_eq]
  split
  · rfl
  · have fold (l : List Task) (x : Stepping) :
        forIn l x (settleBody (finishAttested st).s) =
          l.foldl (fun x t => settleStep (finishAttested st).s t x) x := by
      induction l generalizing x with
      | nil => rfl
      | cons t l ih =>
        rw [List.forIn_cons, settleBody_yield]
        exact ih _
    rw [fold]
    have h := (settleAt_frame_upto st hN (finishAttested st).s.tasks.length (Nat.le_refl _)).2 j hj
    unfold settleAt at h
    rw [List.take_length] at h
    exact h

theorem settlePass_verifying (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) {j : Nat}
    (hv : (st.s.tasks.getD j default).state = TaskVerifying) :
    (settlePass st).s.tasks.getD j default = st.s.tasks.getD j default :=
  settlePass_inert st hN (Or.inl hv)

theorem settlePass_waitingHeld (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) {j : Nat}
    (hr : (st.s.tasks.getD j default).state = TaskRunning) (hw : (st.s.tasks.getD j default).wait = WaitVerifying) :
    (settlePass st).s.tasks.getD j default = st.s.tasks.getD j default :=
  settlePass_inert st hN (Or.inr ⟨hr, hw⟩)

/-- No pass of the settle, nor the settle, writes a verifying task: each pass keeps it (`settlePass_verifying`). -/
theorem settleAttestations_verifying (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) {j : Nat}
    (hv : (st.s.tasks.getD j default).state = TaskVerifying) :
    (settleAttestations st).s.tasks.getD j default = st.s.tasks.getD j default :=
  (SettleRepeat.settle_inv
    (fun x => (x.s.tasks.map (·.id)).Nodup ∧ x.s.tasks.getD j default = st.s.tasks.getD j default)
    (fun x ⟨hxN, hxj⟩ => by
      have hxv : (x.s.tasks.getD j default).state = TaskVerifying := by rw [hxj]; exact hv
      refine ⟨by rw [(settled_pass x hxN).2.2.1]; exact hxN, ?_⟩
      rw [settlePass_verifying _ hxN hxv, hxj])
    st ⟨hN, rfl⟩).2

theorem moveOn_held (x : Stepping) (n : Nat) (c : Handoff) (e : Notice) (w : StepRecord)
    (hb : (passAttested x n).1 = true) (hw : (x.s.tasks.getD n default).wait = WaitAttestation) :
    moveOn x n c e w = (passAttested x n).2 := by
  have hwt : ((x.s.tasks.getD n default).wait == WaitAttestation) = true := by rw [hw]; rfl
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  rw [hwt]
  generalize passAttested x n = p at hb ⊢
  obtain ⟨held, B⟩ := p
  dsimp only at hb ⊢
  subst hb
  simp

/-- doc.go lines 551-569 for the task `T` at index `k` of the settle's input `st` that waits at a step whose work stands,
from the stepping `X` to `Y`: where the merge's gate is not read, or opens on `X`, its pass is recorded (`passedFrom X
k`: where the gate is read, the gate read on `X`; then `T`'s wait left) and it moves on from there on `st`'s plan
carrying its row's report, the step it left ended, at `X`'s time (`MovesFrom`); where the gate is read and shut on `X`,
the pass is held: the gate read on `X`, nothing else moves and nothing else is told, then `T` waits for attestation,
which withdraws the starts still owed at its place (LEGION, 2026-12-16 17:05Z; `HeldMove`). -/
def MovedStep (st : Stepping) (k : Nat) (X Y : Stepping) : Prop :=
  let T := st.s.tasks.getD k default
  let step := (stepAt T T.«at»).1
  let ending := endingOf X.s T step.phase (stepRow st.s T) (entryRun X.s.runs T.id T.«at» step.role).1
  let B := passedFrom X k
  ((¬ GateRead T ∨ GateOpensAt X k) →
    AttestFrame X B ∧ B.s.tasks.getD k default = { T with wait := "" } ∧ Y.«at» = X.«at» ∧
      MovesFrom st.s B k (rowHandoff step.phase (stepRow st.s T)) ending.1 ending.2 Y.s Y.effects) ∧
  (GateRead T → ¬ GateOpensAt X k →
    (∃ M, AttestFrame X M ∧ Y = waitAttestation M k) ∧ (Y.s.tasks.getD k default).wait = WaitAttestation ∧
      (Y.s.tasks.getD k default).state ≠ TaskPassed ∧ HeldMove X k Y)

/-- Queue and notice branches yield to the verifying hold at this task's turn. -/
def GateStepResult (T : Task) (k : Nat) (X normal : Stepping) : Stepping :=
  if aTaskVerifies X.s.tasks then
    if (stepAt T (firstAttesting T)).2 then rejoinedFrom X k false else X
  else normal

/-- One task's settle, including the carried first rejoin and the alternatives to a stale rejoin. -/
def SettleStep (st : Stepping) (k : Nat) (X Y : Stepping) : Prop :=
  let T := st.s.tasks.getD k default
  (Rejoins st.s T →
    ((stepAt T (firstAttesting T)).2 = true → Y = rejoinedFrom X k (decide (RejoinsUnjoined st.s T))) ∧
    ((stepAt T (firstAttesting T)).2 = false → Y = X)) ∧
  (MovesOn st.s T → MovedStep st k X Y) ∧
  (¬ Rejoins st.s T → ¬ MovesOn st.s T →
    (QueuesRead st.s T → Y = GateStepResult T k X
      (queueAttestationRead X (roundsWritten (st.s.tasks.length + 1) st).s T)) ∧
    (TellsUnreadStalled st.s T → Y = GateStepResult T k X (tellGateStalled X T)) ∧
    (TellsWorkStalled st.s T → Y = GateStepResult T k X (tellGateWorkStalled X T)) ∧
    (¬ QueuesRead st.s T → ¬ TellsUnreadStalled st.s T → ¬ TellsWorkStalled st.s T → Y = X))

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

/-- The copy's guard that sends back a task waiting at a step whose work stands (`r2`) holds where it implements nothing
and its work failed, requested changes, is unreported, or its join is no longer current. -/
theorem r2_of {s : State} {T : Task} (hi : implements T = false)
    (hr : WorkRejected s T ∨ WorkUnreported s T ∨ joinedCurrent s.tasks T = false) :
    (!implements T && ((stepRow s T).verdict == VerdictFail ||
      (stepRow s T).decision.state == DecisionChangesRequested || unreported (stepRow s T) ||
      !joinedCurrent s.tasks T)) = true := by
  unfold WorkRejected WorkUnreported at hr
  rcases hr with (h | h) | h | h <;> simp [hi, h]

theorem waiting_r2 {s : State} {T : Task} (h : RejoinsWaiting s T) :
    (!implements T && ((stepRow s T).verdict == VerdictFail ||
      (stepRow s T).decision.state == DecisionChangesRequested || unreported (stepRow s T) ||
      !joinedCurrent s.tasks T)) = true := by
  obtain ⟨hi, -, hr⟩ := h
  rcases hr with h | h | ⟨h, -⟩
  · exact r2_of hi (Or.inl h)
  · exact r2_of hi (Or.inr (Or.inl h))
  · exact r2_of hi (Or.inr (Or.inr h))

/-- A task whose read is queued meets the copy's guard that sends a waiting task back: it implements nothing and its
join is no longer current. -/
theorem r2_of_queues {s : State} {T : Task} (h : QueuesRead s T) :
    (!implements T && ((stepRow s T).verdict == VerdictFail ||
      (stepRow s T).decision.state == DecisionChangesRequested || unreported (stepRow s T) ||
      !joinedCurrent s.tasks T)) = true :=
  r2_of h.1 (Or.inr (Or.inr h.2.2.2.2.1))

/-- A task whose blocked work is told meets the copy's guard that sends a waiting task back. -/
theorem r2_of_tells {s : State} {T : Task} (h : TellsWorkStalled s T) :
    (!implements T && ((stepRow s T).verdict == VerdictFail ||
      (stepRow s T).decision.state == DecisionChangesRequested || unreported (stepRow s T) ||
      !joinedCurrent s.tasks T)) = true :=
  r2_of h.1 (Or.inr (Or.inr h.2.2.2.2.1))

/-- A task whose unread stall is told meets the copy's guard that sends a waiting task back. -/
theorem r2_of_unread {s : State} {T : Task} (h : TellsUnreadStalled s T) :
    (!implements T && ((stepRow s T).verdict == VerdictFail ||
      (stepRow s T).decision.state == DecisionChangesRequested || unreported (stepRow s T) ||
      !joinedCurrent s.tasks T)) = true :=
  r2_of h.1 (Or.inr (Or.inr h.2.2.2.2.1))

theorem bool_not_true {b : Bool} (h : (!b) = true) : b = false := by
  cases b
  · rfl
  · exact absurd h (by decide)

theorem bool_not_false {b : Bool} (h : ¬ (!b) = true) : b = true := by
  cases b
  · exact (h rfl).elim
  · rfl

/-- Where the copy's guard sends the waiting task back (`r2`) and its work is neither rejected nor unreported, it
implements nothing and its join is no longer current. -/
theorem stale_of_r2 {s : State} {T : Task}
    (h : (!implements T && ((stepRow s T).verdict == VerdictFail ||
      (stepRow s T).decision.state == DecisionChangesRequested || unreported (stepRow s T) ||
      !joinedCurrent s.tasks T)) = true)
    (h1 : ¬ WorkRejected s T) (h2 : ¬ WorkUnreported s T) :
    implements T = false ∧ joinedCurrent s.tasks T = false := by
  simp only [Bool.and_eq_true, Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq] at h
  obtain ⟨hi, hr⟩ := h
  unfold WorkRejected at h1
  unfold WorkUnreported at h2
  rcases hr with (h | h) | h
  · exact absurd h h1
  · exact absurd h h2
  · exact ⟨hi, h⟩

/-- The copy's same-snapshot guard (`Step.lean:543`) holds: the work neither failed nor requested changes nor is
unreported, and the gate snapshot is the same. -/
theorem queue_parts {s : State} {T : Task}
    (hq : (!((stepRow s T).verdict == VerdictFail || (stepRow s T).decision.state == DecisionChangesRequested) &&
      !unreported (stepRow s T) && gateSnapshotSame s T) = true) :
    ¬ WorkRejected s T ∧ ¬ WorkUnreported s T ∧ gateSnapshotSame s T = true := by
  refine ⟨fun h => ?_, fun h => ?_, ?_⟩
  · unfold WorkRejected at h
    rcases h with h | h <;> simp [h] at hq
  · unfold WorkUnreported at h
    simp [h] at hq
  · cases hg : gateSnapshotSame s T
    · simp [hg] at hq
    · rfl

/-- The copy's same-snapshot guard fails: the work failed, requested changes or is unreported, or the gate snapshot is
not the same. -/
theorem queue_not {s : State} {T : Task}
    (hq : ¬ (!((stepRow s T).verdict == VerdictFail || (stepRow s T).decision.state == DecisionChangesRequested) &&
      !unreported (stepRow s T) && gateSnapshotSame s T) = true) :
    WorkRejected s T ∨ WorkUnreported s T ∨ gateSnapshotSame s T = false := by
  unfold WorkRejected WorkUnreported
  by_cases h1 : (stepRow s T).verdict = VerdictFail
  · exact Or.inl (Or.inl h1)
  by_cases h2 : (stepRow s T).decision.state = DecisionChangesRequested
  · exact Or.inl (Or.inr h2)
  by_cases h3 : unreported (stepRow s T) = true
  · exact Or.inr (Or.inl h3)
  by_cases h4 : gateSnapshotSame s T = true
  · have h3' : unreported (stepRow s T) = false := Bool.eq_false_iff.mpr h3
    exact (hq (by simp [h1, h2, h3', h4])).elim
  · exact Or.inr (Or.inr (Bool.eq_false_iff.mpr h4))

/-- A task that rejoins waiting is not one whose read is queued. -/
theorem waiting_not_queues {s : State} {T : Task} (h : RejoinsWaiting s T) (hq : QueuesRead s T) : False := by
  rcases h.2.2 with h1 | h1 | ⟨-, h1 | ⟨-, h1 | h1 | h1⟩⟩
  · exact hq.2.2.1 h1
  · exact hq.2.2.2.1 h1
  · rw [hq.2.2.2.2.2.1] at h1
    exact Bool.noConfusion h1
  · rw [hq.2.2.2.2.2.2.1] at h1
    exact Bool.noConfusion h1
  · rw [hq.2.2.2.2.2.2.2.1] at h1
    exact Bool.noConfusion h1
  · rw [hq.2.2.2.2.2.2.2.2] at h1
    exact Bool.noConfusion h1

/-- A task that rejoins waiting is not one whose blocked work is told: its join is not blocked, or its pass moved. -/
theorem waiting_not_tells {s : State} {T : Task} (h : RejoinsWaiting s T) (hw : TellsWorkStalled s T) : False := by
  rcases h.2.2 with h1 | h1 | ⟨-, h1 | ⟨h1 | h1, -⟩⟩
  · exact hw.2.2.1 h1
  · exact hw.2.2.2.1 h1
  · rw [hw.2.2.2.2.2.1] at h1
    exact Bool.noConfusion h1
  · rw [hw.2.2.2.2.2.2.2.1] at h1
    exact Bool.noConfusion h1
  · rw [hw.2.2.2.2.2.2.2.2] at h1
    exact Bool.noConfusion h1

/-- A pass that went stale (`passMoved`) has a read of its head standing. -/
theorem readStands_of_passMoved {s : State} {t : Task} (h : passMoved s t = true) : readStands s t = true := by
  unfold passMoved at h
  simp only [Bool.and_eq_true] at h
  exact h.1.2

/-- A task that rejoins waiting is not one whose unread stall is told: its join is not blocked, or its pass moved, and
a moved pass has a read of its head standing. -/
theorem waiting_not_unread {s : State} {T : Task} (h : RejoinsWaiting s T) (hu : TellsUnreadStalled s T) :
    False := by
  rcases h.2.2 with h1 | h1 | ⟨-, h1 | ⟨h1 | h1, -⟩⟩
  · exact hu.2.2.1 h1
  · exact hu.2.2.2.1 h1
  · rw [hu.2.2.2.2.2.1] at h1
    exact Bool.noConfusion h1
  · rw [hu.2.2.2.2.2.2.2.2] at h1
    exact Bool.noConfusion h1
  · have h2 := readStands_of_passMoved h1
    rw [hu.2.2.2.2.2.2.1] at h2
    exact Bool.noConfusion h2

/-- A task whose read is queued is not one whose blocked work is told: a read of its head stands in the one case and
not in the other. -/
theorem queues_not_tells {s : State} {T : Task} (hq : QueuesRead s T) (hw : TellsWorkStalled s T) : False := by
  have h1 := hq.2.2.2.2.2.2.1
  rw [hw.2.2.2.2.2.2.1] at h1
  exact Bool.noConfusion h1

/-- A task whose read is queued is not one whose unread stall is told: its needs are done and a run of it stands in
the one case and not in the other. -/
theorem queues_not_unread {s : State} {T : Task} (hq : QueuesRead s T) (hu : TellsUnreadStalled s T) : False := by
  rcases hu.2.2.2.2.2.2.2.1 with h1 | h1
  · rw [hq.2.2.2.2.2.2.2.1] at h1
    exact Bool.noConfusion h1
  · rw [hq.2.2.2.2.2.2.2.2] at h1
    exact Bool.noConfusion h1

/-- A task whose unread stall is told is not one whose blocked work is told: a read of its head stands only in the
latter. -/
theorem unread_not_tells {s : State} {T : Task} (hu : TellsUnreadStalled s T) (hw : TellsWorkStalled s T) : False := by
  have h1 := hu.2.2.2.2.2.2.1
  rw [hw.2.2.2.2.2.2.1] at h1
  exact Bool.noConfusion h1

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
      !((stepRow s T).decision.state == DecisionApproved && carriedTo T (stepRow s T).decision.head &&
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
      !((stepRow s T).decision.state == DecisionApproved && carriedTo T (stepRow s T).decision.head &&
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

/-- Where the copy's guard sends the waiting task back (`r2`) and its same-snapshot guard fails, it rejoins waiting. -/
theorem waiting_of_r2 {s : State} {T : Task} (hw : WaitsSettled s T)
    (h : (!implements T && ((stepRow s T).verdict == VerdictFail ||
      (stepRow s T).decision.state == DecisionChangesRequested || unreported (stepRow s T) ||
      !joinedCurrent s.tasks T)) = true)
    (hq : ¬ (!((stepRow s T).verdict == VerdictFail || (stepRow s T).decision.state == DecisionChangesRequested) &&
      !unreported (stepRow s T) && gateSnapshotSame s T) = true) :
    RejoinsWaiting s T := by
  have hn := queue_not hq
  simp only [Bool.and_eq_true, Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq] at h
  obtain ⟨hi, hr⟩ := h
  refine ⟨hi, hw, ?_⟩
  rcases hn with hn | hn | hn
  · exact Or.inl hn
  · exact Or.inr (Or.inl hn)
  · unfold WorkRejected WorkUnreported
    rcases hr with (h | h) | h
    · exact Or.inl h
    · exact Or.inr (Or.inl h)
    · exact Or.inr (Or.inr ⟨h, Or.inl hn⟩)

/-- Where the copy's guard sends the waiting task back (`r2`), its same-snapshot guard holds, no read of its head
stands, its needs are done on the tasks the rounds leave and a run of it stands, its read is queued
(`Step.lean:544-549`). -/
theorem queues_of_r2 {s : State} {T : Task} (hw : WaitsSettled s T)
    (h : (!implements T && ((stepRow s T).verdict == VerdictFail ||
      (stepRow s T).decision.state == DecisionChangesRequested || unreported (stepRow s T) ||
      !joinedCurrent s.tasks T)) = true)
    (hq : (!((stepRow s T).verdict == VerdictFail || (stepRow s T).decision.state == DecisionChangesRequested) &&
      !unreported (stepRow s T) && gateSnapshotSame s T) = true)
    (ha : (!readStands s T) = true) (hd : inputsDone (finishedTasks s) T = true)
    (hrun : (latestRunAt s.runs T.id T.«at»).2 = true) :
    QueuesRead s T := by
  obtain ⟨h1, h2, h3⟩ := queue_parts hq
  obtain ⟨hi, hj⟩ := stale_of_r2 h h1 h2
  exact ⟨hi, hw, h1, h2, hj, h3, bool_not_true ha, hd, hrun⟩

/-- Where the copy's guard sends the waiting task back (`r2`), its same-snapshot guard holds, no read of its head
stands, none can be queued (a need not done on the tasks the rounds leave, or no run of it) and its join is blocked,
its unread stall is told (`Step.lean:550-552`). -/
theorem unread_of_r2 {s : State} {T : Task} (hw : WaitsSettled s T)
    (h : (!implements T && ((stepRow s T).verdict == VerdictFail ||
      (stepRow s T).decision.state == DecisionChangesRequested || unreported (stepRow s T) ||
      !joinedCurrent s.tasks T)) = true)
    (hq : (!((stepRow s T).verdict == VerdictFail || (stepRow s T).decision.state == DecisionChangesRequested) &&
      !unreported (stepRow s T) && gateSnapshotSame s T) = true)
    (ha : (!readStands s T) = true)
    (hn : inputsDone (finishedTasks s) T = false ∨ (latestRunAt s.runs T.id T.«at»).2 = false)
    (hb : T.joinBlocked = true) :
    TellsUnreadStalled s T := by
  obtain ⟨h1, h2, h3⟩ := queue_parts hq
  obtain ⟨hi, hj⟩ := stale_of_r2 h h1 h2
  exact ⟨hi, hw, h1, h2, hj, h3, bool_not_true ha, hn, hb⟩

/-- Where the copy's guard sends the waiting task back (`r2`), its same-snapshot guard holds, no read of its head
stands, none can be queued and its join is not blocked, it rejoins waiting (`Step.lean:556`). -/
theorem waiting_of_unread {s : State} {T : Task} (hw : WaitsSettled s T)
    (h : (!implements T && ((stepRow s T).verdict == VerdictFail ||
      (stepRow s T).decision.state == DecisionChangesRequested || unreported (stepRow s T) ||
      !joinedCurrent s.tasks T)) = true)
    (hq : (!((stepRow s T).verdict == VerdictFail || (stepRow s T).decision.state == DecisionChangesRequested) &&
      !unreported (stepRow s T) && gateSnapshotSame s T) = true)
    (hn : inputsDone (finishedTasks s) T = false ∨ (latestRunAt s.runs T.id T.«at»).2 = false)
    (hb : ¬ T.joinBlocked = true) :
    RejoinsWaiting s T := by
  obtain ⟨h1, h2, -⟩ := queue_parts hq
  obtain ⟨hi, hj⟩ := stale_of_r2 h h1 h2
  exact ⟨hi, hw, Or.inr (Or.inr ⟨hj, Or.inr ⟨Or.inl (Bool.eq_false_iff.mpr hb), Or.inr hn⟩⟩)⟩

/-- Where the copy's guard sends the waiting task back (`r2`), its same-snapshot guard holds, a read of its head
stands, its join is blocked and its pass did not move (`passMoved`), its blocked work is told (`settlePass` in
Step.lean). -/
theorem tells_of_r2 {s : State} {T : Task} (hw : WaitsSettled s T)
    (h : (!implements T && ((stepRow s T).verdict == VerdictFail ||
      (stepRow s T).decision.state == DecisionChangesRequested || unreported (stepRow s T) ||
      !joinedCurrent s.tasks T)) = true)
    (hq : (!((stepRow s T).verdict == VerdictFail || (stepRow s T).decision.state == DecisionChangesRequested) &&
      !unreported (stepRow s T) && gateSnapshotSame s T) = true)
    (ha : ¬ (!readStands s T) = true) (hb : (T.joinBlocked && !passMoved s T) = true) :
    TellsWorkStalled s T := by
  obtain ⟨h1, h2, h3⟩ := queue_parts hq
  obtain ⟨hi, hj⟩ := stale_of_r2 h h1 h2
  simp only [Bool.and_eq_true, Bool.not_eq_true'] at hb
  exact ⟨hi, hw, h1, h2, hj, h3, bool_not_false ha, hb.1, hb.2⟩

/-- Where the copy's guard sends the waiting task back (`r2`), its same-snapshot guard holds, a read of its head
stands, and its join is not blocked or its pass moved (`passMoved`), it rejoins waiting (`settlePass` in Step.lean). -/
theorem waiting_of_standing {s : State} {T : Task} (hw : WaitsSettled s T)
    (h : (!implements T && ((stepRow s T).verdict == VerdictFail ||
      (stepRow s T).decision.state == DecisionChangesRequested || unreported (stepRow s T) ||
      !joinedCurrent s.tasks T)) = true)
    (hq : (!((stepRow s T).verdict == VerdictFail || (stepRow s T).decision.state == DecisionChangesRequested) &&
      !unreported (stepRow s T) && gateSnapshotSame s T) = true)
    (ha : ¬ (!readStands s T) = true) (hb : ¬ (T.joinBlocked && !passMoved s T) = true) :
    RejoinsWaiting s T := by
  obtain ⟨h1, h2, -⟩ := queue_parts hq
  obtain ⟨hi, hj⟩ := stale_of_r2 h h1 h2
  have hbm : T.joinBlocked = false ∨ passMoved s T = true := by
    cases hjb : T.joinBlocked
    · exact Or.inl rfl
    · cases hm : passMoved s T
      · rw [hjb, hm] at hb
        exact (hb rfl).elim
      · exact Or.inr rfl
  exact ⟨hi, hw, Or.inr (Or.inr ⟨hj, Or.inr ⟨hbm, Or.inl (bool_not_false ha)⟩⟩)⟩

theorem moves_of_r2 {s : State} {T : Task} (hw : WaitsSettled s T) (hl : ReviewLets s T)
    (h : (!implements T && ((stepRow s T).verdict == VerdictFail ||
      (stepRow s T).decision.state == DecisionChangesRequested || unreported (stepRow s T) ||
      !joinedCurrent s.tasks T)) = false) :
    MovesOn s T := by
  refine ⟨hw, fun ⟨hi, hr⟩ => ?_, hl⟩
  exact Bool.noConfusion ((r2_of hi hr).symm.trans h)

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
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact ⟨_, hout (h3 hh hc ha)⟩
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => ⟨_, hout ho⟩) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => ⟨_, hout ho⟩) (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => ⟨_, hout ho⟩) (fun ho => ⟨_, hout ho⟩)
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
  have hP := passAttested_other x j hw hk
  cases hb : (passAttested x j).1
  · rw [movesFrom_other (moveOn_moves x j c e w (s := x.s) (passAttested_attests x j) hj hN hb) hk]
    exact hP
  · rw [moveOn_held x j c e w hb hw]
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

-- The old `split` simplifies the whole body of `settleBody` at each of the loop's splits, past the heartbeats; the new
-- `split` reduces only the `if` it splits.
set_option backward.split false in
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
  rw [joinInputs_view hView, joinedCurrent_view hView, gateSnapshotSame_finishAttested st,
    readStands_finishAttested st, passMoved_finishAttested st, finishAttested_runs] at hy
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
        ((¬ GateRead (st.s.tasks.getD n default) ∨ GateOpensAt (settleAt st n) n) →
          (∃ l, y.effects = st.effects ++ l ∧ EndsStep st.s (st.s.tasks.getD n default) l) ∧
          MovedOn st n (y.s.tasks.getD n default) y.effects) ∧
        (GateRead (st.s.tasks.getD n default) → ¬ GateOpensAt (settleAt st n) n →
          (y.s.tasks.getD n default).wait = WaitAttestation ∧ (y.s.tasks.getD n default).state ≠ TaskPassed)) →
      (QueuesRead st.s (st.s.tasks.getD n default) →
        GateOutcome st n (st.s.tasks.getD n default) (y.s.tasks.getD n default)
          (y.s.tasks.getD n default = st.s.tasks.getD n default ∧
            AsksRead (roundsWritten (st.s.tasks.length + 1) st).s (st.s.tasks.getD n default) y.effects)) →
      (TellsWorkStalled st.s (st.s.tasks.getD n default) →
        GateOutcome st n (st.s.tasks.getD n default) (y.s.tasks.getD n default)
          (y.s.tasks.getD n default = st.s.tasks.getD n default ∧ ∃ l, y.effects = st.effects ++ l ∧
            ((settleAt st n).s.told.contains (stallTold (settleAt st n).s (st.s.tasks.getD n default)) = false →
              ∃ f ∈ l, f.kind = EffectNotice ∧
                f.notice = gateWorkStalledNotice (settleAt st n).s (st.s.tasks.getD n default)))) →
      (TellsUnreadStalled st.s (st.s.tasks.getD n default) →
        GateOutcome st n (st.s.tasks.getD n default) (y.s.tasks.getD n default)
          (y.s.tasks.getD n default = st.s.tasks.getD n default ∧ ∃ l, y.effects = st.effects ++ l ∧
            ((settleAt st n).s.told.contains (stallTold (settleAt st n).s (st.s.tasks.getD n default)) = false →
              ∃ f ∈ l, f.kind = EffectNotice ∧
                f.notice = gateStalledNotice (settleAt st n).s (st.s.tasks.getD n default)))) →
      Good st n y := fun y h1 h2 h3 h4 h5 => ⟨h1, h2, h3, h4, h5⟩
  have hStep : ∀ y, (Rejoins st.s (st.s.tasks.getD n default) →
      ((stepAt (st.s.tasks.getD n default) (firstAttesting (st.s.tasks.getD n default))).2 = true →
        y = rejoinedFrom x n (decide (RejoinsUnjoined st.s (st.s.tasks.getD n default)))) ∧
      ((stepAt (st.s.tasks.getD n default) (firstAttesting (st.s.tasks.getD n default))).2 = false → y = x)) →
      (MovesOn st.s (st.s.tasks.getD n default) → MovedStep st n x y) →
      (¬ Rejoins st.s (st.s.tasks.getD n default) →
        ¬ MovesOn st.s (st.s.tasks.getD n default) →
        (QueuesRead st.s (st.s.tasks.getD n default) → y = GateStepResult (st.s.tasks.getD n default) n x
          (queueAttestationRead x (roundsWritten (st.s.tasks.length + 1) st).s (st.s.tasks.getD n default))) ∧
        (TellsUnreadStalled st.s (st.s.tasks.getD n default) → y = GateStepResult (st.s.tasks.getD n default) n x
          (tellGateStalled x (st.s.tasks.getD n default))) ∧
        (TellsWorkStalled st.s (st.s.tasks.getD n default) → y = GateStepResult (st.s.tasks.getD n default) n x
          (tellGateWorkStalled x (st.s.tasks.getD n default))) ∧
        (¬ QueuesRead st.s (st.s.tasks.getD n default) → ¬ TellsUnreadStalled st.s (st.s.tasks.getD n default) →
          ¬ TellsWorkStalled st.s (st.s.tasks.getD n default) → y = x)) →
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
    have hQno : ¬ QueuesRead st.s T := fun c => idleNo hRI c.2.1.1 c.2.1.2.1
    have hWno : ¬ TellsWorkStalled st.s T := fun c => idleNo hRI c.2.1.1 c.2.1.2.1
    have hUno : ¬ TellsUnreadStalled st.s T := fun c => idleNo hRI c.2.1.1 c.2.1.2.1
    obtain ⟨hF, -⟩ := rejoin_frame x n
    refine hQ.step (rejoin_step hQ.1 (fun _ _ _ _ => hSx n)) hF (fun k hk hkl => rowsOf_rejoin x n (hRk k hk hkl))
      (by rw [hU]; exact hd)
      (hGood _ (fun c hok => ⟨fun hv => ?_, fun hv => ?_⟩) (fun c => ?_)
        (fun c => absurd c hQno) (fun c => absurd c hWno) (fun c => absurd c hUno)) hyAt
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
      have hQno : ¬ QueuesRead st.s T := by
        intro c
        have hUT := hwaits c.2.1
        subst hUT
        rw [settled_guard c.2.1] at hg
        exact Bool.false_ne_true hg
      have hWno : ¬ TellsWorkStalled st.s T := by
        intro c
        have hUT := hwaits c.2.1
        subst hUT
        rw [settled_guard c.2.1] at hg
        exact Bool.false_ne_true hg
      have hUno : ¬ TellsUnreadStalled st.s T := by
        intro c
        have hUT := hwaits c.2.1
        subst hUT
        rw [settled_guard c.2.1] at hg
        exact Bool.false_ne_true hg
      exact hQ.skip (hGood _ (fun c _ => absurd c hRno) (fun c => absurd c hMno) (fun c => absurd c hQno)
          (fun c => absurd c hWno) (fun c => absurd c hUno)) hyAt
        (hStep _ (fun c => absurd c hRno) (fun c => absurd c hMno)
          (fun _ _ => ⟨fun c => absurd c hQno, fun c => absurd c hUno, fun c => absurd c hWno, fun _ _ _ => rfl⟩))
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
        have rejects : WaitsSettled st.s T → False := fun c => by
          rw [stands_r1 c.2.2.2.2] at hr1
          exact Bool.false_ne_true hr1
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
            (hGood _ (fun _ hok => ⟨fun hv => ?_, fun hv => ?_⟩) (fun c => absurd c hMno)
              (fun c => (rejects c.2.1).elim) (fun c => (rejects c.2.1).elim)
              (fun c => (rejects c.2.1).elim)) hyAt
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
          exact hQ.skip (hGood _ (fun c _ => absurd c hRno) (fun c => absurd c hMno)
              (fun c => (rejects c.2.1).elim) (fun c => (rejects c.2.1).elim)
              (fun c => (rejects c.2.1).elim)) hyAt
            (hStep _ (fun c => absurd c hRno) (fun c => absurd c hMno)
              (fun _ _ => ⟨fun c => (rejects c.2.1).elim, fun c => (rejects c.2.1).elim,
                fun c => (rejects c.2.1).elim, fun _ _ _ => rfl⟩))
      · rename_i hr1
        split at hy
        · rename_i hr2
          have hws : WaitsSettled st.s T := ⟨hr, hw, hj, ho, stands_of_r1 (Bool.eq_false_iff.mpr hr1)⟩
          have hR0 : (finishAttested st).s = (roundsWritten (st.s.tasks.length + 1) st).s :=
            congrArg Stepping.s (finishAttested_eq st)
          have hi : implements T = false := by
            have h := hr2
            simp only [Bool.and_eq_true, Bool.not_eq_true'] at h
            exact h.1
          have noMove : ¬ MovesOn st.s T := fun c => by
            rw [moves_r2 c] at hr2
            exact Bool.false_ne_true hr2
          have rejoinGoal : (aTaskVerifies x.s.tasks = true ∨ RejoinsWaiting st.s T) →
              rejoinAttester x n false = settleAt st (n + 1) →
              LoopQ st (n + 1) (rejoinAttester x n false) := by
            intro why hyAt
            have hix : implements (x.s.tasks.getD n default) = false := by rw [hxU]; exact hi
            have full : (stepAt T (firstAttesting T)).2 = true →
                rejoinAttester x n false = rejoinedFrom x n false := fun hok =>
              rejoin_full x n hix (by rw [hxU]; exact hok)
            have noop : (stepAt T (firstAttesting T)).2 = false → rejoinAttester x n false = x := fun hok =>
              rejoin_noop x n (by rw [hxU]; exact hok)
            have heldOutcome : ∀ {P : Prop}, (RejoinsWaiting st.s T → False) →
                GateOutcome st n T ((rejoinAttester x n false).s.tasks.getD n default) P := by
              intro P hno
              refine ⟨fun hv => ?_, fun hv => ⟨fun hok => held false hi hok hv,
                fun hok => (congrArg (fun y : Stepping => y.s.tasks.getD n default) (noop hok)).trans hxU⟩⟩
              rcases why with hv' | hRW
              · rw [← hXat, hv'] at hv
                exact (Bool.false_ne_true hv.symm).elim
              · exact (hno hRW).elim
            have gateStep : ∀ normal, (RejoinsWaiting st.s T → False) →
                rejoinAttester x n false = GateStepResult T n x normal := by
              intro normal hno
              rcases why with hv | hRW
              · cases hok : (stepAt T (firstAttesting T)).2
                · simpa [GateStepResult, hv, hok] using noop hok
                · simpa [GateStepResult, hv, hok] using full hok
              · exact (hno hRW).elim
            obtain ⟨hF, -⟩ := rejoin_frame x n false
            refine hQ.step (rejoin_step hQ.1 (fun _ _ _ _ => hSx n)) hF
              (fun k hk hkl => rowsOf_rejoin x n (hRk k hk hkl)) hdn
              (hGood _ (fun _ hok => ⟨fun hv => ?_, fun hv => held false hi hok hv⟩)
                (fun c => (noMove c).elim) (fun c => heldOutcome (fun h => waiting_not_queues h c))
                (fun c => heldOutcome (fun h => waiting_not_tells h c))
                (fun c => heldOutcome (fun h => waiting_not_unread h c))) hyAt
              (hStep _ (fun _ => ⟨fun hok => ?_, noop⟩) (fun c => (noMove c).elim)
                (fun hn _ => ⟨fun c => gateStep _ (fun h => waiting_not_queues h c),
                  fun c => gateStep _ (fun h => waiting_not_unread h c),
                  fun c => gateStep _ (fun h => waiting_not_tells h c), fun q u w => ?_⟩))
              (DoneInv.rejoin hQ.2.2.2.2.2.2 hxl hix)
            · obtain ⟨h1, l, hl, hj⟩ := rejoin_exact x n hxl hix (by rw [hxU]; exact hok)
                  (by rw [hXat]; exact hv) false
              rw [hxU] at h1 hj
              exact ⟨h1, mx ++ l, by rw [hl, hmx, List.append_assoc], asks hj⟩
            · rw [decide_eq_false (fun hu => hr1 (unjoined_r1 hu))]
              exact full hok
            · refine (hn (Rejoins.waiting ?_)).elim
              by_cases hg : (!((stepRow st.s T).verdict == VerdictFail ||
                  (stepRow st.s T).decision.state == DecisionChangesRequested) &&
                  !unreported (stepRow st.s T) && gateSnapshotSame st.s T) = true
              · by_cases hs : (!readStands st.s T) = true
                · have hmissing : inputsDone (finishedTasks st.s) T = false ∨
                      (latestRunAt st.s.runs T.id T.«at»).2 = false := by
                    cases hd : inputsDone (finishedTasks st.s) T
                    · exact Or.inl rfl
                    · cases hl : (latestRunAt st.s.runs T.id T.«at»).2
                      · exact Or.inr rfl
                      · exact (q (queues_of_r2 hws hr2 hg hs hd hl)).elim
                  cases hb : T.joinBlocked
                  · exact waiting_of_unread hws hr2 hg hmissing (Bool.eq_false_iff.mp hb)
                  · exact (u (unread_of_r2 hws hr2 hg hs hmissing hb)).elim
                · cases hb : (T.joinBlocked && !passMoved st.s T)
                  · exact waiting_of_standing hws hr2 hg hs (Bool.eq_false_iff.mp hb)
                  · exact (w (tells_of_r2 hws hr2 hg hs hb)).elim
              · exact waiting_of_r2 hws hr2 hg
          split at hy
          · rename_i hv
            injection hy with hy
            subst hy
            exact rejoinGoal (Or.inl hv) hyAt
          · rename_i hv
            have hvAt : aTaskVerifies (settleAt st n).s.tasks ≠ true := by rw [← hXat]; exact hv
            have gateNormal : ∀ {P : Prop} {outT : Task}, P → GateOutcome st n T outT P :=
              fun h => ⟨fun _ => h, fun h' => (hvAt h').elim⟩
            have stepNormal : ∀ normal, GateStepResult T n x normal = normal := by
              intro normal
              simp [GateStepResult, hv]
            have noUnjoined : ¬ RejoinsUnjoined st.s T := fun h => hr1 (unjoined_r1 h)
            -- The notice of an unread stall, reached where no read stands, none can be queued and the join is blocked
            -- (`Step.lean:550-552`): the architect is told once, and no task moves.
            have unreadGoal : TellsUnreadStalled st.s T → tellGateStalled x T = settleAt st (n + 1) →
                LoopQ st (n + 1) (tellGateStalled x T) := by
              intro hUS hyAt
              have hRno : ¬ Rejoins st.s T := by
                rintro (c | c | c)
                · exact idleNo c hr hw
                · exact waiting_not_unread c hUS
                · exact noUnjoined c
              have hMno : ¬ MovesOn st.s T := fun c => by
                rw [moves_r2 c] at hr2; exact Bool.false_ne_true hr2
              have hQno : ¬ QueuesRead st.s T := fun c => queues_not_unread c hUS
              have hWno : ¬ TellsWorkStalled st.s T := fun c => unread_not_tells hUS c
              have hSg := same_tellGate x T
              obtain ⟨e, he, hne⟩ := tellGate_effects x T
              refine hQ.step (hQ.1.same_step hSg) (hSg.whole.frame n)
                (fun k _ _ => RowsOf.of_eq (rows_tellGate x _)) hdn
                (hGood _ (fun c _ => absurd c hRno) (fun c => absurd c hMno) (fun c => absurd c hQno)
                  (fun c => absurd c hWno) (fun _ => gateNormal ⟨?_, mx ++ e, ?_, fun hc => ?_⟩)) hyAt
                (hStep _ (fun c => absurd c hRno) (fun c => absurd c hMno)
                  (fun _ _ => ⟨fun c => absurd c hQno, fun _ => (stepNormal _).symm, fun c => absurd c hWno, fun _ c _ => absurd hUS c⟩))
                (fun k hdk hnd => hQ.2.2.2.2.2.2 k (by rw [hSg.1] at hdk; exact hdk) hnd)
              · rw [hSg.1]
                exact hxU
              · rw [he, hmx, List.append_assoc]
              · rw [← hXat] at hc
                obtain ⟨f, hf, hk, hnt⟩ := hne hc
                refine ⟨f, List.mem_append_right _ hf, hk, ?_⟩
                rw [hnt, ← hXat]
            split at hy
            · rename_i hq
              split at hy
              · rename_i ha
                have hrsS : readStands (finishAttested st).s T = false := by
                  rw [readStands_finishAttested]; exact bool_not_true ha
                split at hy
                · rename_i hd
                  have hd' : inputsDone (finishedTasks st.s) T = true := by
                    rw [← finishAttested_tasks st]; exact hd
                  split at hy
                  · rename_i hc
                    -- `Step.lean:545-549`: the snapshot the same, no read of the head standing, its needs done and a
                    -- run of it standing: the read of the task's head is queued, and no task moves.
                    injection hy with hy
                    subst hy
                    have hrunS : (latestRunAt (finishAttested st).s.runs T.id T.«at»).2 = true :=
                      (atRun_snd x _ T).symm.trans hc
                    have hrun : (latestRunAt st.s.runs T.id T.«at»).2 = true := by
                      rw [← (finishAttested_frame st).1]; exact hrunS
                    rw [atRun_fst x _ T hd hrsS] at hyAt ⊢
                    have hQR : QueuesRead st.s T := queues_of_r2 hws hr2 hq ha hd' hrun
                    have hRno : ¬ Rejoins st.s T := by
                      rintro (c | c | c)
                      · exact idleNo c hr hw
                      · exact waiting_not_queues c hQR
                      · exact noUnjoined c
                    have hMno : ¬ MovesOn st.s T := fun c => by
                      rw [moves_r2 c] at hr2; exact Bool.false_ne_true hr2
                    have hWno : ¬ TellsWorkStalled st.s T := fun c => queues_not_tells hQR c
                    have hUno : ¬ TellsUnreadStalled st.s T := fun c => queues_not_unread hQR c
                    have hSq := same_queue x (finishAttested st).s T
                    refine hQ.step (hQ.1.same_step hSq) (hSq.whole.frame n)
                      (fun k _ _ => RowsOf.of_eq (rows_queue x _ _)) hdn
                      (hGood _ (fun c _ => absurd c hRno) (fun c => absurd c hMno) (fun _ => gateNormal ⟨?_, ?_⟩)
                        (fun c => absurd c hWno) (fun c => absurd c hUno)) hyAt
                      (hStep _ (fun c => absurd c hRno) (fun c => absurd c hMno)
                        (fun _ _ => ⟨fun _ => by rw [stepNormal, hR0], fun c => absurd c hUno, fun c => absurd c hWno,
                          fun c _ _ => absurd hQR c⟩))
                      (fun k hdk hnd => hQ.2.2.2.2.2.2 k (by rw [hSq.1] at hdk; exact hdk) hnd)
                    · rw [hSq.1]
                      exact hxU
                    · rw [← hR0]
                      exact queue_reads x _ T ⟨hd, hrsS, hrunS⟩
                  · rename_i hc
                    have hn : inputsDone (finishedTasks st.s) T = false ∨ (latestRunAt st.s.runs T.id T.«at»).2 = false :=
                      Or.inr (by
                        rw [← (finishAttested_frame st).1]
                        exact (atRun_snd x _ T).symm.trans (Bool.eq_false_iff.mpr hc))
                    split at hy
                    · rename_i hb
                      injection hy with hy
                      subst hy
                      exact unreadGoal (unread_of_r2 hws hr2 hq ha hn hb) hyAt
                    · rename_i hb
                      injection hy with hy
                      subst hy
                      exact rejoinGoal (Or.inr (waiting_of_unread hws hr2 hq hn hb)) hyAt
                · rename_i hd
                  have hn : inputsDone (finishedTasks st.s) T = false ∨ (latestRunAt st.s.runs T.id T.«at»).2 = false :=
                    Or.inl (by rw [← finishAttested_tasks st]; exact Bool.eq_false_iff.mpr hd)
                  split at hy
                  · rename_i hb
                    injection hy with hy
                    subst hy
                    exact unreadGoal (unread_of_r2 hws hr2 hq ha hn hb) hyAt
                  · rename_i hb
                    injection hy with hy
                    subst hy
                    exact rejoinGoal (Or.inr (waiting_of_unread hws hr2 hq hn hb)) hyAt
              · rename_i ha
                split at hy
                · rename_i hb
                  -- `settlePass` in Step.lean: the snapshot the same, a read of the head standing, the join blocked and
                  -- the pass not moved (`passMoved`): the architect is told the work the head lacks, once, and no task
                  -- moves.
                  injection hy with hy
                  subst hy
                  have hTW : TellsWorkStalled st.s T := tells_of_r2 hws hr2 hq ha hb
                  have hRno : ¬ Rejoins st.s T := by
                    rintro (c | c | c)
                    · exact idleNo c hr hw
                    · exact waiting_not_tells c hTW
                    · exact noUnjoined c
                  have hMno : ¬ MovesOn st.s T := fun c => by
                    rw [moves_r2 c] at hr2; exact Bool.false_ne_true hr2
                  have hQno : ¬ QueuesRead st.s T := fun c => queues_not_tells c hTW
                  have hUno : ¬ TellsUnreadStalled st.s T := fun c => unread_not_tells c hTW
                  have hSw := same_tellWork x T
                  obtain ⟨e, he, hne⟩ := tellWork_effects x T
                  refine hQ.step (hQ.1.same_step hSw) (hSw.whole.frame n)
                    (fun k _ _ => RowsOf.of_eq (rows_tellWork x _)) hdn
                    (hGood _ (fun c _ => absurd c hRno) (fun c => absurd c hMno) (fun c => absurd c hQno)
                      (fun _ => gateNormal ⟨?_, mx ++ e, ?_, fun hc => ?_⟩) (fun c => absurd c hUno)) hyAt
                    (hStep _ (fun c => absurd c hRno) (fun c => absurd c hMno)
                      (fun _ _ => ⟨fun c => absurd c hQno, fun c => absurd c hUno, fun _ => (stepNormal _).symm,
                        fun _ _ c => absurd hTW c⟩))
                    (fun k hdk hnd => hQ.2.2.2.2.2.2 k (by rw [hSw.1] at hdk; exact hdk) hnd)
                  · rw [hSw.1]
                    exact hxU
                  · rw [he, hmx, List.append_assoc]
                  · rw [← hXat] at hc
                    obtain ⟨f, hf, hk, hnt⟩ := hne hc
                    refine ⟨f, List.mem_append_right _ hf, hk, ?_⟩
                    rw [hnt, ← hXat]
                · -- A read of the head standing, the join not blocked or the pass moved: the task rejoins.
                  rename_i hb
                  injection hy with hy
                  subst hy
                  exact rejoinGoal (Or.inr (waiting_of_standing hws hr2 hq ha hb)) hyAt
            · rename_i hq
              injection hy with hy
              subst hy
              exact rejoinGoal (Or.inr (waiting_of_r2 hws hr2 hq)) hyAt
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
            have hQno : ¬ QueuesRead st.s T := fun c => hr2 (r2_of_queues c)
            have hWno : ¬ TellsWorkStalled st.s T := fun c => hr2 (r2_of_tells c)
            have hUno : ¬ TellsUnreadStalled st.s T := fun c => hr2 (r2_of_unread c)
            exact hQ.skip (hGood _ (fun c _ => absurd c hRno) (fun c => absurd c hMno) (fun c => absurd c hQno)
                (fun c => absurd c hWno) (fun c => absurd c hUno)) hyAt
              (hStep _ (fun c => absurd c hRno) (fun c => absurd c hMno)
                (fun _ _ => ⟨fun c => absurd c hQno, fun c => absurd c hUno, fun c => absurd c hWno,
                  fun _ _ _ => rfl⟩))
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
            have hQno : ¬ QueuesRead st.s T := fun c => hr2 (r2_of_queues c)
            have hWno : ¬ TellsWorkStalled st.s T := fun c => hr2 (r2_of_tells c)
            have hUno : ¬ TellsUnreadStalled st.s T := fun c => hr2 (r2_of_unread c)
            refine hQ.step (move_step hQ.1 hSx hxl hxN (by rw [hU, hUT]; exact hr) (by rw [hU, hUT]; exact hw) _ _ _
                (by rw [hU, hUT]; exact (endingOf_fields _ _ _ _ _).1))
              hF (fun k hk hkl => rowsOf_moveOn x n _ _ _ hxl hxN (hRk k hk hkl)) hdn
              (hGood _ (fun c _ => ?_) (fun c => ⟨fun g => ?_, fun g1 g2 => ?_⟩) (fun c => absurd c hQno)
                (fun c => absurd c hWno) (fun c => absurd c hUno)) hyAt
              (hStep _ (fun c => ?_) (fun _ => ?_) (fun _ hm => absurd hmv hm))
              (DoneInv.move hQ.2.2.2.2.2.2 hXat (hxU.trans hT.symm) (by rw [hT]; exact hmv) hnst hxl hxN _ _ _)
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
              rcases moveOn_ends x n _ _ _ hxl hwx with ⟨hb, -⟩ | ⟨-, l, hl, f, hf, hk, hs⟩
              · rw [hh] at hb; exact absurd hb Bool.false_ne_true
              · refine ⟨⟨mx ++ l, by rw [hl, hmx, List.append_assoc], f, List.mem_append_right _ hf, hk, ?_⟩, ?_⟩
                · obtain ⟨e1, e2, e3, e4, e5⟩ := endingOf_fields x.s T (stepAt T T.«at»).1.phase (stepRow st.s T)
                    (entryRun x.s.runs T.id T.«at» (stepAt T T.«at»).1.role).1
                  rw [hs, workedEnd_ending]
                  exact ⟨e1, e2, e3, e4, e5, rfl⟩
                · unfold MovedOn
                  dsimp only [rowHandoff]
                  rw [← hXat, hT]
                  have hpf := passAttested_passedFrom x n hxa hwx hh
                  obtain ⟨hAF, -, -⟩ := passAttested_through hxl hh
                  have hmv := moveOn_moves x n (rowHandoff (stepAt T T.«at»).1.phase (stepRow st.s T))
                    (endingOf x.s T (stepAt T T.«at»).1.phase (stepRow st.s T)
                      (entryRun x.s.runs T.id T.«at» (stepAt T T.«at»).1.role).1).1
                    (endingOf x.s T (stepAt T T.«at»).1.phase (stepRow st.s T)
                      (entryRun x.s.runs T.id T.«at» (stepAt T T.«at»).1.role).1).2 (s := st.s)
                    ((passAttested_attests x n).trans (hxa.trans ha.symm)) hxl hxN hh
                  dsimp only [rowHandoff] at hmv
                  rw [hpf] at hAF hmv
                  refine ⟨_, _, hxU, hAF, ?_, hmv, ⟨[], ?_⟩, Or.inl ?_⟩
                  · rw [← hpf, hPass hh, hxU]
                  · rw [List.append_nil]; congr 2; simp only [bne_iff_ne, ne_eq, ite_not]
                  · congr 4; simp only [bne_iff_ne, ne_eq, ite_not]
            · have hb : (passAttested x n).1 = true := hHeld.mpr ⟨by rw [hxU]; exact g1, by rw [hXat]; exact g2⟩
              rcases moveOn_ends x n _ _ _ hxl hwx with ⟨-, h1, -, h3⟩ | ⟨hb', -⟩
              · exact ⟨h1, h3 hsx⟩
              · rw [hb] at hb'; exact Bool.noConfusion hb'
            · exfalso
              rcases c with c | c | c
              · exact idleNo c hr hw
              · exact hr2 (waiting_r2 c)
              · exact hr1 (unjoined_r1 c)
            · unfold MovedStep
              dsimp only
              rw [hT]
              refine ⟨fun g => ?_, fun g1 g2 => ?_⟩
              · have hh : (passAttested x n).1 = false := by
                  cases hb : (passAttested x n).1
                  · rfl
                  · obtain ⟨gr, ng⟩ := hHeld.mp hb
                    rw [hxU] at gr
                    rcases g with g | g
                    · exact absurd gr g
                    · exact absurd g ng
                have hpf := passAttested_passedFrom x n hxa hwx hh
                obtain ⟨hAF, -, -⟩ := passAttested_through hxl hh
                have hmv := moveOn_moves x n (rowHandoff (stepAt T T.«at»).1.phase (stepRow st.s T))
                  (endingOf x.s T (stepAt T T.«at»).1.phase (stepRow st.s T)
                    (entryRun x.s.runs T.id T.«at» (stepAt T T.«at»).1.role).1).1
                  (endingOf x.s T (stepAt T T.«at»).1.phase (stepRow st.s T)
                    (entryRun x.s.runs T.id T.«at» (stepAt T T.«at»).1.role).1).2 (s := st.s)
                  ((passAttested_attests x n).trans (hxa.trans ha.symm)) hxl hxN hh
                rw [hpf] at hAF hmv
                refine ⟨hAF, by rw [← hpf, hPass hh, hxU], by rw [moveOn_at_through hh, hpf, passedFrom_at], ?_⟩
                refine movesFrom_congr hmv ?_ ?_ <;> congr 2 <;> simp only [rowHandoff, bne_iff_ne, ne_eq, ite_not]
              · have hb : (passAttested x n).1 = true := hHeld.mpr ⟨by rw [hxU]; exact g1, g2⟩
                rcases moveOn_ends x n _ _ _ hxl hwx with ⟨-, h1, -, h3⟩ | ⟨hb', -⟩
                · refine ⟨?_, h1, h3 hsx, ?_⟩
                  · rw [moveOn_held x n _ _ _ hb hwx]
                    obtain ⟨M, hF, hP, -⟩ := passAttested_held hxl hb
                    exact ⟨M, hF, hP⟩
                  · rw [moveOn_held x n _ _ _ hb hwx]
                    exact held_writes x n hwx hb
                · rw [hb] at hb'; exact Bool.noConfusion hb'

/-! ## The ancestry read the rounds ask -/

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
    · exact grows_with_tasks _ _
  · exact (((grows_mootOwed _ _ _).trans (grows_with_tasks _ _)).trans (grows_clearRejoinedRound _ _ _ _)).trans
      (grows_emit _ _)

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
    | exact grows_queue _ _ _
    | exact grows_atRun _ _ _
    | exact (same_tellGate _ _).2.2.2
    | exact (same_tellWork _ _).2.2.2
    | (obtain ⟨m, hm, -⟩ := waits_moveOn 0 x _ _ _ _; exact ⟨m, hm⟩)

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

/-- In a settle pass, task `T` at index `j` becomes `outT` and the pass adds effects `m`.
A verifying task at `settleAt st j` takes precedence over rejoins, queued reads and stall notices.

doc.go lines 562-569 read the gate on the issue at `T`'s move, after the moves the settle made before it: the stepping
`settleAt st j`. Where the gate is not read (`GateRead`), or is read and opens there (`GateOpensAt`), `T` moves on
(`MovedOn`: its pass recorded, it leaves its place as lines 551-557 say, carrying its row's report) and its step
ends with its row's claim and record; where the gate is read and shut there, `T` still waits for attestation, not
passed.

The fifth clause is the making done read whole: the rounds of lines 651-652 repeated until a round makes none
(`finishedTasks`), a task one of them makes done is that done task at the end. The sixth is the ask of lines 320-322
and 569-570: a passed task whose ancestry read is due has that read asked in the step. The seventh bounds the making
done: a task done at the end and not in the input was made done where its attestation was complete by the rounds'
reading, by its own move, or by the rounds the merge's gate runs at another task's move (`DoneOrigin`). The eighth to
tenth replace a rejoin where the snapshot the task's last join carried is the one its gate reads now
(`settlePass` in Step.lean), the task implementing nothing, waiting at a step whose work stands, neither rejected nor
unreported, its join no longer current. Where its read can be queued (`QueuesRead`: no read of its head standing, its
needs done on the tasks the rounds leave, a run of it at its place), it is left as it is and the ancestry read of its
head is asked. Where a read stands, its join is blocked and its pass did not move (`TellsWorkStalled`, `passMoved`), it
is left as it is, and where the stepping at its step does not hold the told record of its stall (`stallTold`), the
architect's notice naming the work its head does not contain is emitted. Where no read stands, none can be queued and
its join is blocked (`TellsUnreadStalled`), it is left as it is, and, where that record is not held, the architect's
notice of the stall (`gateStalledNotice`) is emitted. Where a told record is held, nothing is told again: the clauses
claim no progress beyond the one notice. Where no read is queued and its join is not blocked, or a read stands and its
pass moved, it rejoins (`RejoinsWaiting`, the second clause).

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
    EndsStep s T m ∧ MovedOn st j outT (st.effects ++ m)) ∧
  (MovesOn s T → GateRead T → ¬ GateOpensAt (settleAt st j) j →
    outT.wait = WaitAttestation ∧ outT.state ≠ TaskPassed) ∧
  (((finishedTasks s).getD j default).state = TaskDone → outT = (finishedTasks s).getD j default) ∧
  (T.state = TaskPassed → ReadDue s T → AsksRead s T (st.effects ++ m)) ∧
  (outT.state = TaskDone → T.state ≠ TaskDone → DoneOrigin st j) ∧
  (QueuesRead s T → GateOutcome st j T outT
    (outT = T ∧ AsksRead (roundsWritten (st.s.tasks.length + 1) st).s T (st.effects ++ m))) ∧
  (TellsWorkStalled s T → GateOutcome st j T outT (outT = T ∧
    ((settleAt st j).s.told.contains (stallTold (settleAt st j).s T) = false →
      ∃ f ∈ m, f.kind = EffectNotice ∧ f.notice = gateWorkStalledNotice (settleAt st j).s T))) ∧
  (TellsUnreadStalled s T → GateOutcome st j T outT (outT = T ∧
    ((settleAt st j).s.told.contains (stallTold (settleAt st j).s T) = false →
      ∃ f ∈ m, f.kind = EffectNotice ∧ f.notice = gateStalledNotice (settleAt st j).s T)))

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

/-- If no task rejoins, moves on, tells a stall or takes a verifying hold in place of a read,
the chain keeps the rounds' tasks and emits only tells and reads. -/
theorem chain_left {st A : Stepping} (hC : SettleChain st A)
    (hL : ∀ k, k < (finishedTasks st.s).length →
      ¬ Rejoins st.s (st.s.tasks.getD k default) ∧ ¬ MovesOn st.s (st.s.tasks.getD k default))
    (hW : ∀ k, k < (finishedTasks st.s).length →
      ¬ TellsUnreadStalled st.s (st.s.tasks.getD k default) ∧ ¬ TellsWorkStalled st.s (st.s.tasks.getD k default))
    (hQ : ∀ k, k < (finishedTasks st.s).length → QueuesRead st.s (st.s.tasks.getD k default) →
      (stepAt (st.s.tasks.getD k default) (firstAttesting (st.s.tasks.getD k default))).2 = true →
      aTaskVerifies (finishedTasks st.s) = false) :
    A.s.tasks = finishedTasks st.s ∧ AttestFrame st A := by
  obtain ⟨X, -, hAF, ht, hend, hs, -⟩ := hC
  have hX : ∀ k, k ≤ (finishedTasks st.s).length → (X k).s.tasks = (X 0).s.tasks ∧ AttestFrame (X 0) (X k) := by
    intro k
    induction k with
    | zero => intro _; exact ⟨rfl, AttestFrame.refl _⟩
    | succ k ih =>
      intro hk
      obtain ⟨ih1, ih2⟩ := ih (by omega)
      have h := hs k (by omega)
      unfold SettleStep at h
      dsimp only at h
      have h3 := h.2.2 (hL k (by omega)).1 (hL k (by omega)).2
      by_cases hq : QueuesRead st.s (st.s.tasks.getD k default)
      · rw [h3.1 hq]
        unfold GateStepResult
        by_cases hv : aTaskVerifies (X k).s.tasks = true
        · rw [if_pos hv]
          cases hok : (stepAt (st.s.tasks.getD k default) (firstAttesting (st.s.tasks.getD k default))).2
          · simpa only [hok, Bool.false_eq_true, ↓reduceIte] using And.intro ih1 ih2
          · rw [ih1, ht, hQ k (by omega) hq hok] at hv
            exact (Bool.false_ne_true hv).elim
        · rw [if_neg hv]
          exact ⟨(same_queue _ _ _).1.trans ih1, ih2.trans (queueAttestationRead_frame _ _ _)⟩
      · rw [h3.2.2.2 hq (hW k (by omega)).1 (hW k (by omega)).2]
        exact ⟨ih1, ih2⟩
  obtain ⟨h1, h2⟩ := hX _ (Nat.le_refl _)
  rw [← hend]
  exact ⟨h1.trans ht, hAF.trans h2⟩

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
step is rejoined, none moves on, and none has its read queued or its stall told (it waits at no step). -/
theorem step_before_first_step {st X Y : Stepping} {k : Nat} (h : SettleStep st k X Y)
    (h0 : (st.s.tasks.getD k default).«at» = 0) : Y = X := by
  unfold SettleStep at h
  dsimp only at h
  obtain ⟨hr, hm⟩ := before_first_step_not_rejoined (s := st.s) h0
  have hs : (stepAt (st.s.tasks.getD k default) (st.s.tasks.getD k default).«at»).2 = false := by
    rw [h0]; exact stepAt_zero _
  refine (h.2.2 hr hm).2.2.2 (fun c => ?_) (fun c => ?_) (fun c => ?_)
  · have ho := c.2.1.2.2.2.1
    rw [hs] at ho
    exact Bool.false_ne_true ho
  · have ho := c.2.1.2.2.2.1
    rw [hs] at ho
    exact Bool.false_ne_true ho
  · have ho := c.2.1.2.2.2.1
    rw [hs] at ho
    exact Bool.false_ne_true ho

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
  obtain ⟨a1, a2, a3, a4, a5, a6, a7⟩ := h1
  obtain ⟨b1, b2, b3, b4, b5, b6, b7⟩ := h2
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact entryOutput_unique (a3 hh hc ha) (b3 hh hc ha)
      · refine two_ways (a4 hh hc ha)
          (fun hb => And.intro (a5 hh hc ha hb) (And.intro (a6 hh hc ha hb) (a7 hh hc ha hb)))
          (b4 hh hc ha) (fun hb => And.intro (b5 hh hc ha hb) (And.intro (b6 hh hc ha hb) (b7 hh hc ha hb)))
          entryOutput_unique ?_
        rintro ⟨x5, x6, x7⟩ ⟨y5, y6, y7⟩
        refine two_bools x5 (fun ht => And.intro (x6 ht) (x7 ht)) y5 (fun ht => And.intro (y6 ht) (y7 ht))
          entryOutput_unique ?_
        rintro ⟨x6, x7⟩ ⟨y6, y7⟩
        exact two_bools x6 x7 y6 y7 entryOutput_unique entryOutput_unique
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

theorem stepping_eq {a b : Stepping} (hs : a.s = b.s) (he : a.effects = b.effects) (ha : a.«at» = b.«at») :
    a = b := by
  cases a
  cases b
  dsimp only at hs he ha
  subst hs he ha
  rfl

/-- A task's move fixes the stepping it leaves. -/
theorem movedStep_unique {st : Stepping} {k : Nat} {X Y1 Y2 : Stepping} (h1 : MovedStep st k X Y1)
    (h2 : MovedStep st k X Y2) : Y1 = Y2 := by
  unfold MovedStep at h1 h2
  dsimp only at h1 h2
  by_cases hg : ¬ GateRead (st.s.tasks.getD k default) ∨ GateOpensAt X k
  · obtain ⟨-, -, a1, m1⟩ := h1.1 hg
    obtain ⟨-, -, a2, m2⟩ := h2.1 hg
    obtain ⟨hs, he⟩ := movesFrom_unique m1 m2
    exact stepping_eq hs he (a1.trans a2.symm)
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
    · have h1' := h1.2.2 hr hm
      have h2' := h2.2.2 hr hm
      by_cases hq : QueuesRead st.s (st.s.tasks.getD k default)
      · rw [h1'.1 hq, h2'.1 hq]
      · by_cases hu : TellsUnreadStalled st.s (st.s.tasks.getD k default)
        · rw [h1'.2.1 hu, h2'.2.1 hu]
        · by_cases hw : TellsWorkStalled st.s (st.s.tasks.getD k default)
          · rw [h1'.2.2.1 hw, h2'.2.2.1 hw]
          · rw [h1'.2.2.2 hq hu hw, h2'.2.2.2 hq hu hw]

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
    fun c g1 g2 => ?_, fun hd => ?_, fun hp hd => ?_, fun hd hnd => hL.2.2.2.2.2.2 j hd hnd,
    fun c => ⟨fun hv => ?_, ((hL.2.2.2.1 j (by rw [hlen]; exact hj)).2.2.1 c).2⟩,
    fun c => ⟨fun hv => ?_, ((hL.2.2.2.1 j (by rw [hlen]; exact hj)).2.2.2.1 c).2⟩,
    fun c => ⟨fun hv => ?_, ((hL.2.2.2.1 j (by rw [hlen]; exact hj)).2.2.2.2 c).2⟩⟩⟩
  · have hS := finishAttested_done st hj hp hc
    rw [hL.2.1 j (by rw [hS])]
    exact hS
  · obtain ⟨h1, l, hl, hj'⟩ := ((hL.2.2.2.1 j (by rw [hlen]; exact hj)).1 c hok).1 hv
    rw [hm] at hl
    have := List.append_cancel_left hl
    subst this
    exact ⟨h1, hj'⟩
  · exact ((hL.2.2.2.1 j (by rw [hlen]; exact hj)).1 c hok).2 hv
  · obtain ⟨⟨l, hl, he⟩, hmv⟩ := ((hL.2.2.2.1 j (by rw [hlen]; exact hj)).2.1 c).1 hg
    rw [hm] at hl hmv
    have := List.append_cancel_left hl
    subst this
    exact ⟨he, hmv⟩
  · exact ((hL.2.2.2.1 j (by rw [hlen]; exact hj)).2.1 c).2 g1 g2
  · rw [← finishAttested_tasks] at hd ⊢
    exact hL.2.1 j hd
  · rw [← hm]
    exact settle_reads st hN ha hlin j hj hp hd
  · obtain ⟨h1, h2⟩ := ((hL.2.2.2.1 j (by rw [hlen]; exact hj)).2.2.1 c).1 hv
    refine ⟨h1, ?_⟩
    rw [← hm]
    exact h2
  · obtain ⟨h1, l, hl, hn⟩ := ((hL.2.2.2.1 j (by rw [hlen]; exact hj)).2.2.2.1 c).1 hv
    rw [hm] at hl
    have := List.append_cancel_left hl
    subst this
    exact ⟨h1, hn⟩
  · obtain ⟨h1, l, hl, hn⟩ := ((hL.2.2.2.1 j (by rw [hlen]; exact hj)).2.2.2.2 c).1 hv
    rw [hm] at hl
    have := List.append_cancel_left hl
    subst this
    exact ⟨h1, hn⟩

/-- A blocked task that would tell a gate stall instead waits for the verifier if it has an attesting place. -/
theorem settlePass_holdsPending (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup)
    (ha : st.s.attests = true) (hl : st.s.lingers = false) {j : Nat} (hj : j < st.s.tasks.length)
    (hv : aTaskVerifies st.s.tasks = true)
    (hp : TellsUnreadStalled st.s (st.s.tasks.getD j default) ∨
      TellsWorkStalled st.s (st.s.tasks.getD j default))
    (hok : (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true) :
    (settlePass st).s.tasks.getD j default = { st.s.tasks.getD j default with wait := WaitVerifying } := by
  obtain ⟨m, -, hall⟩ := settle_rule st hN ha hl
  have hv' := settleAt_aTaskVerifies st hN j hv
  have hw : WaitsSettled st.s (st.s.tasks.getD j default) := hp.elim (·.2.1) (·.2.1)
  have h := hall j hj
  obtain ⟨-, -, -, -, -, -, -, -, hwork, hunread⟩ := h
  have hd : DoneOrSame (verifyingHeld (st.s.tasks.getD j default)) ((settlePass st).s.tasks.getD j default) :=
    hp.elim (fun p => ((hunread p).2 hv').1 hok) (fun p => ((hwork p).2 hv').1 hok)
  have he : verifyingHeld (st.s.tasks.getD j default) =
      { st.s.tasks.getD j default with wait := WaitVerifying } := by
    have hh : holdable (st.s.tasks.getD j default) = true := by
      unfold holdable
      rw [hw.1, hw.2.1]
      all_goals decide
    unfold verifyingHeld
    rw [ite_eq_left hh]
  rw [he] at hd
  exact hd.of_ne (by change (st.s.tasks.getD j default).state ≠ TaskPassed; rw [hw.1]; decide)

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
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · rw [hout (h3 hh hc ha)]; exact hw _ rfl
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => by rw [hout ho]; exact hw _ hwait) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => by rw [hout ho]; exact hw _ hwait)
          (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => by rw [hout ho]; exact hw _ hwait) (fun ho => by rw [hout ho]; exact hw _ hwait)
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

/-- The appended effects and last effect identifier after the first `n` snapshot tasks, while a task
verifies. `workflow/settle.go:152-162` tries the return (nonzero last implementation) and then
the rejoin (nonempty line) before `forwardWaits`. The rejoin branch tells the unchanged-snapshot notice
only where no task verifies, so here it appends nothing. Holds keep the line and implementation place,
so these guards can read the snapshot task. `workflow/attest.go:242-246` checks the read's kind and
payload against both the original effects and the earlier reads in this pass. -/
def verifyingForwardPrefix (st : Stepping) : Nat → List Effect × Core.EffectID
  | 0 => ([], st.s.lastEffect)
  | n + 1 =>
    let acc := verifyingForwardPrefix st n
    let t := st.s.tasks.getD n default
    if (returnsLacking st.s t && lastImplementation t != 0) = true then acc
    else if (rejoinsUnread st.s t && !t.line.isEmpty) = true then acc
    else if (forwardWaits st.s t).2 = true then
      let read : ReadForward := { task := t.id, «from» := (forwardWaits st.s t).1, to := t.pullHead }
      if (st.effects ++ acc.1).any (fun e => e.kind == EffectReadForward && e.forward == read) then acc
      else
        let id := acc.2 + 1
        (acc.1 ++ [{ (default : Effect) with id := id, kind := EffectReadForward, forward := read }], id)
    else acc

/-- The inactive pass emits nothing; otherwise its effect frame is the entire snapshot traversal. -/
def verifyingForwardWrites (st : Stepping) : List Effect × Core.EffectID :=
  if (!st.s.attests || st.s.lingers) = true then ([], st.s.lastEffect)
  else verifyingForwardPrefix st st.s.tasks.length

private theorem verifyingForwardPrefix_lastEffect (st : Stepping) (n : Nat) :
    (verifyingForwardPrefix st n).2 = st.s.lastEffect + Int64.ofNat (verifyingForwardPrefix st n).1.length := by
  induction n with
  | zero => exact (Int64.add_zero _).symm
  | succ n ih =>
    let t := st.s.tasks.getD n default
    by_cases hr : (returnsLacking st.s t && lastImplementation t != 0) = true <;> dsimp only [t] at hr
    · simpa only [verifyingForwardPrefix, ite_eq_left hr] using ih
    by_cases hj : (rejoinsUnread st.s t && !t.line.isEmpty) = true <;> dsimp only [t] at hj
    · simpa only [verifyingForwardPrefix, ite_eq_right hr, ite_eq_left hj] using ih
    by_cases hf : (forwardWaits st.s t).2 = true <;> dsimp only [t] at hf
    · let read : ReadForward := { task := t.id, «from» := (forwardWaits st.s t).1, to := t.pullHead }
      by_cases hd : (st.effects ++ (verifyingForwardPrefix st n).1).any
          (fun e => e.kind == EffectReadForward && e.forward == read) = true <;> dsimp only [read, t] at hd
      · simpa only [verifyingForwardPrefix, ite_eq_right hr, ite_eq_right hj, ite_eq_left hf,
          ite_eq_left hd] using ih
      · simp only [verifyingForwardPrefix, ite_eq_right hr, ite_eq_right hj, ite_eq_left hf, ite_eq_right hd, ih,
          List.length_append, List.length_singleton, Int64.ofNat_add, Int64.add_assoc] <;> rfl
    · simpa only [verifyingForwardPrefix, ite_eq_right hr, ite_eq_right hj, ite_eq_right hf] using ih

/-- The effect identifier advances once for each read appended by the pass. -/
theorem verifyingForwardWrites_lastEffect (st : Stepping) :
    (verifyingForwardWrites st).2 = st.s.lastEffect + Int64.ofNat (verifyingForwardWrites st).1.length := by
  by_cases hg : (!st.s.attests || st.s.lingers) = true
  · rw [verifyingForwardWrites, ite_eq_left hg] <;> exact (Int64.add_zero _).symm
  · simpa only [verifyingForwardWrites, ite_eq_right hg] using
      verifyingForwardPrefix_lastEffect st st.s.tasks.length

private theorem lacking_stepAt_empty {t : Task} {p : Int64} (h : t.line = []) :
    (stepAt t p).2 = false := by
  unfold stepAt
  rw [h]
  split
  · rfl
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, List.length_nil] at hc
    exact absurd (Int64.le_trans (Int64.not_lt.mp hc.1) (Int64.not_lt.mp hc.2)) (by decide)

/-- While a task verifies, the settle's last pass keeps the rows and records eligible returns and
rejoins as waits for that verifying. Only the forward-read fallback may append effects. -/
theorem returnLacking_verifying_full (st : Stepping) (hnd : (st.s.tasks.map (·.id)).Nodup)
    (hv : aTaskVerifies st.s.tasks = true) :
    ∃ L : List Task, (returnLacking st).s.tasks = L ∧ (returnLacking st).s.rows = st.s.rows ∧
      L.map (·.id) = st.s.tasks.map (·.id) ∧ (∀ j < st.s.tasks.length,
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
          rejoinsUnread st.s (st.s.tasks.getD j default) = false → L.getD j default = st.s.tasks.getD j default)) ∧
      ((returnLacking st).effects = st.effects ++ (verifyingForwardWrites st).1 ∧
        (returnLacking st).s.lastEffect = (verifyingForwardWrites st).2 ∧
        (returnLacking st).s.lastEffect = st.s.lastEffect + Int64.ofNat (verifyingForwardWrites st).1.length ∧
        returnLacking st = { st with
          s := { st.s with tasks := L, lastEffect := st.s.lastEffect + Int64.ofNat (verifyingForwardWrites st).1.length },
          effects := st.effects ++ (verifyingForwardWrites st).1 }) := by
  have hcount := verifyingForwardWrites_lastEffect st
  by_cases hg : (!st.s.attests || st.s.lingers) = true
  · rw [returnLacking_eq, ite_eq_left hg, verifyingForwardWrites, ite_eq_left hg]
    simp only [verifyingForwardWrites, ite_eq_left hg] at hcount
    simp only [Bool.or_eq_true, Bool.not_eq_true'] at hg
    refine ⟨st.s.tasks, rfl, rfl, rfl, fun j _ => ⟨fun hr _ => ?_, fun hu _ _ _ => ?_,
      fun _ => Or.inl rfl, fun _ _ => rfl⟩, (List.append_nil _).symm, rfl, hcount, ?_⟩
    · exfalso
      unfold returnsLacking at hr
      rcases hg with hg | hg <;> simp [hg] at hr
    · exfalso
      unfold rejoinsUnread at hu
      rcases hg with hg | hg <;> simp [hg] at hu
    · rw [← hcount, List.append_nil]
  · rw [returnLacking_eq, ite_eq_right hg, verifyingForwardWrites, ite_eq_right hg]
    simp only [verifyingForwardWrites, ite_eq_right hg] at hcount
    let X := fun j => st.s.tasks.getD j default
    let F := verifyingForwardPrefix st
    let base (x : Stepping) : Stepping :=
      { x with s := { x.s with tasks := st.s.tasks, lastEffect := st.s.lastEffect }, effects := st.effects }
    let P : Nat → Stepping → Prop := fun n x =>
      x.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ aTaskVerifies x.s.tasks = true ∧
      base x = st ∧ (x.effects = st.effects ++ (F n).1 ∧ x.s.lastEffect = (F n).2) ∧
      ∀ j < st.s.tasks.length,
        (j < n → returnsLacking st.s (X j) = true → lastImplementation (X j) ≠ 0 →
          x.s.tasks.getD j default = verifyingHeld (X j)) ∧
        (j < n → rejoinsUnread st.s (X j) = true →
          (returnsLacking st.s (X j) = false ∨ lastImplementation (X j) = 0) → implements (X j) = false →
          (stepAt (X j) (firstAttesting (X j))).2 = true → x.s.tasks.getD j default = verifyingHeld (X j)) ∧
        (j < n → (returnsLacking st.s (X j) = true ∨ rejoinsUnread st.s (X j) = true) →
          x.s.tasks.getD j default = X j ∨ x.s.tasks.getD j default = verifyingHeld (X j)) ∧
        (¬ (j < n ∧ (returnsLacking st.s (X j) = true ∨ rejoinsUnread st.s (X j) = true)) →
          x.s.tasks.getD j default = X j)
    have h0 : P 0 st := ⟨rfl, hv, rfl, ⟨(List.append_nil _).symm, rfl⟩, fun j _ =>
      ⟨fun h => absurd h (Nat.not_lt_zero _), fun h => absurd h (Nat.not_lt_zero _),
        fun h => absurd h (Nat.not_lt_zero _), fun _ => rfl⟩⟩
    let out := (forIn (m := Id) st.s.tasks st fun t p => pure (ForInStep.yield (lackingStep st.s t p))).run
    have hout : P st.s.tasks.length out := SettleFrame.forIn_pos st.s.tasks st
        (fun t p => pure (ForInStep.yield (lackingStep st.s t p))) P h0 (by
      intro n hn x hx
      refine ⟨lackingStep st.s (X n) x, rfl, ?_⟩
      obtain ⟨hids, hvx, hbase, ⟨he, hc⟩, hall⟩ := hx
      have hn' : n < x.s.tasks.length := by rw [SettleFrame.length_of_ids hids]; exact hn
      -- Earlier iterations have not written the current task.
      have hxn : x.s.tasks.getD n default = X n := (hall n hn).2.2.2 (by omega)
      have hkk : (taskIndex x.s.tasks (X n).id).1 = n := by
        rw [← hxn, SettleFrame.taskIndex_nodup (by rw [hids]; exact hnd) hn']
      have hlt : lackingTask x (X n) = X n := by
        show x.s.tasks.getD (taskIndex x.s.tasks (X n).id).1 default = X n
        rw [hkk, hxn]
      have hself : (waitVerifying x n).s.tasks.getD n default = verifyingHeld (X n) := by
        rw [waitVerifying_getD_self x n hn', hxn]
      have hwait (hnamed : returnsLacking st.s (X n) = true ∨ rejoinsUnread st.s (X n) = true)
          (hnext : F (n + 1) = F n) : P (n + 1) (waitVerifying x n) := by
        have hW := waitVerifying_tasks x n
        have hframe : base (waitVerifying x n) = st ∧
            ((waitVerifying x n).effects = st.effects ++ (F (n + 1)).1 ∧
              (waitVerifying x n).s.lastEffect = (F (n + 1)).2) := by
          rw [hnext]
          rcases waitVerifying_cases x n with e | ⟨-, e⟩ <;> rw [e] <;> exact ⟨hbase, he, hc⟩
        refine ⟨hW.2.1.trans hids, (waitVerifying_aTaskVerifies x n).trans hvx, hframe.1, hframe.2,
          fun j hj => ⟨fun hjn hjr hji => ?_, fun hjn hju hjl hjm hjo => ?_,
            fun hjn hjr => ?_, fun hnot' => ?_⟩⟩
        · by_cases hjn' : j = n
          · subst j; exact hself
          · rcases waitVerifying_getD x n j with e | ⟨hjn'', -⟩
            · rw [e]; exact (hall j hj).1 (by omega) hjr hji
            · exact absurd hjn'' hjn'
        · by_cases hjn' : j = n
          · subst j; exact hself
          · rcases waitVerifying_getD x n j with e | ⟨hjn'', -⟩
            · rw [e]; exact (hall j hj).2.1 (by omega) hju hjl hjm hjo
            · exact absurd hjn'' hjn'
        · by_cases hjn' : j = n
          · subst j; exact Or.inr hself
          · rcases waitVerifying_getD x n j with e | ⟨hjn'', -⟩
            · rw [e]; exact (hall j hj).2.2.1 (by omega) hjr
            · exact absurd hjn'' hjn'
        · by_cases hjn' : j = n
          · subst j; exact absurd ⟨Nat.lt_succ_self _, hnamed⟩ hnot'
          · rcases waitVerifying_getD x n j with e | ⟨hjn'', -⟩
            · rw [e]; exact (hall j hj).2.2.2 fun ⟨_, h2⟩ => hnot' ⟨by omega, h2⟩
            · exact absurd hjn'' hjn'
      have hkeep (y : Stepping) (ht : y.s.tasks = x.s.tasks) (hy : base y = st)
          (hf : y.effects = st.effects ++ (F (n + 1)).1 ∧ y.s.lastEffect = (F (n + 1)).2)
          (hret : returnsLacking st.s (X n) = true → lastImplementation (X n) ≠ 0 → False)
          (hjoin : rejoinsUnread st.s (X n) = true → implements (X n) = false →
            (stepAt (X n) (firstAttesting (X n))).2 = true →
            x.s.tasks.getD n default = verifyingHeld (X n)) : P (n + 1) y := by
        refine ⟨by rw [ht, hids], by rw [ht, hvx], hy, hf, fun j hj => ?_⟩
        rw [ht]
        refine ⟨fun hjn hjr hji => ?_, fun hjn hju hjl hjm hjo => ?_, fun hjn hjr => ?_, fun hnot' => ?_⟩
        · by_cases hjn' : j = n
          · subst j; exact (hret hjr hji).elim
          · exact (hall j hj).1 (by omega) hjr hji
        · by_cases hjn' : j = n
          · subst j; exact hjoin hju hjm hjo
          · exact (hall j hj).2.1 (by omega) hju hjl hjm hjo
        · by_cases hjn' : j = n
          · subst j; exact Or.inl hxn
          · exact (hall j hj).2.2.1 (by omega) hjr
        · by_cases hjn' : j = n
          · subst j; exact hxn
          · exact (hall j hj).2.2.2 fun ⟨_, h2⟩ => hnot' ⟨by omega, h2⟩
      unfold lackingStep
      rw [hlt]
      by_cases hr : (returnsLacking st.s (X n) && lastImplementation (X n) != 0) = true
      · rw [ite_eq_left hr, ite_eq_left hv, hkk]
        have hnamed := hr
        simp only [Bool.and_eq_true] at hnamed
        exact hwait (Or.inl hnamed.1) (by
          dsimp only [X] at hr
          simp only [F, verifyingForwardPrefix, ite_eq_left hr])
      · rw [ite_eq_right hr]
        have hnr (hr' : returnsLacking st.s (X n) = true) (hi : lastImplementation (X n) ≠ 0) : False :=
          hr (by simpa only [Bool.and_eq_true, bne_iff_ne, ne_eq] using And.intro hr' hi)
        by_cases hq : (rejoinsUnread st.s (X n) && !(X n).line.isEmpty) = true
        · -- The unchanged-snapshot notice is told only where no task verifies; here the branch rejoins.
          have hstall : ¬ (!aTaskVerifies st.s.tasks && (X n).state == TaskRunning && !passMoved st.s (X n) &&
              gateSnapshotSame st.s (X n)) = true := by
            simp only [hv, Bool.not_true, Bool.false_and, Bool.false_eq_true, not_false_eq_true]
          rw [ite_eq_left hq, ite_eq_right hstall, hkk]
          have hnext : F (n + 1) = F n := by
            dsimp only [X] at hr hq
            simp only [F, verifyingForwardPrefix, ite_eq_right hr, ite_eq_left hq]
          rcases rejoin_of_verifying x n hvx with hsame | hheld
          · rw [hsame]
            refine hkeep x rfl hbase (by rw [hnext]; exact ⟨he, hc⟩) hnr ?_
            intro _ hi hok
            have hheld := rejoin_verifying x n (c := false) (by rw [hxn]; exact hi) (by rw [hxn]; exact hok) hvx
            have hsame' := hsame.symm.trans hheld
            exact (congrArg (fun y : Stepping => y.s.tasks.getD n default) hsame').trans hself
          · rw [hheld]
            have hnamed := hq
            simp only [Bool.and_eq_true] at hnamed
            exact hwait (Or.inr hnamed.1) hnext
        · rw [ite_eq_right hq]
          have hnojoin : rejoinsUnread st.s (X n) = true → implements (X n) = false →
              (stepAt (X n) (firstAttesting (X n))).2 = true →
              x.s.tasks.getD n default = verifyingHeld (X n) := by
            intro hu _ hok
            cases hl : (X n).line with
            | nil => rw [lacking_stepAt_empty hl] at hok; contradiction
            | cons a l => exact (hq (by simp [hu, hl])).elim
          by_cases hf : (forwardWaits st.s (X n)).2 = true
          · rw [ite_eq_left hf]
            have hread : base (readForward x (X n) (forwardWaits st.s (X n)).1) = st :=
              readForward_of (P := fun y => base y = st) hbase (fun _ _ => hbase) _ _
            refine hkeep _ (readForward_tasks _ _ _) hread ?_ hnr hnojoin
            let read : ReadForward :=
              { task := (X n).id, «from» := (forwardWaits st.s (X n)).1, to := (X n).pullHead }
            dsimp only [X] at hr hq hf
            by_cases hd : (st.effects ++ (F n).1).any
                (fun e => e.kind == EffectReadForward && e.forward == read) = true <;>
              constructor <;>
              simp only [F, X, read] at hd <;>
              simp only [F, X, readForward, verifyingForwardPrefix, ite_eq_right hr, ite_eq_right hq, ite_eq_left hf,
                emit, he, hc, hd, Bool.false_eq_true, ↓reduceIte, List.append_assoc]
          · rw [ite_eq_right hf]
            refine hkeep x rfl hbase ?_ hnr hnojoin
            have hnext : F (n + 1) = F n := by
              dsimp only [X] at hr hq hf
              simp only [F, verifyingForwardPrefix, ite_eq_right hr, ite_eq_right hq, ite_eq_right hf]
            rw [hnext]
            exact ⟨he, hc⟩)
    obtain ⟨hids, -, hbase, hframe, hall⟩ := hout
    have hrows : out.s.rows = st.s.rows := by
      have hrows' := congrArg (fun y : Stepping => y.s.rows) hbase
      simpa only [base] using hrows'
    have hlast := hframe.2.trans hcount
    have hwhole : out =
        { st with s := { st.s with tasks := out.s.tasks, lastEffect := out.s.lastEffect }, effects := out.effects } :=
      congrArg (fun y : Stepping =>
        { y with s := { y.s with tasks := out.s.tasks, lastEffect := out.s.lastEffect }, effects := out.effects })
        hbase
    refine ⟨out.s.tasks, rfl, hrows, hids, fun j hj => ⟨(hall j hj).1 hj, (hall j hj).2.1 hj,
      (hall j hj).2.2.1 hj, fun hr hu => (hall j hj).2.2.2 ?_⟩,
      hframe.1, hframe.2, hlast, ?_⟩
    · rintro ⟨-, h | h⟩
      · exact absurd (h.symm.trans hr) (by decide)
      · exact absurd (h.symm.trans hu) (by decide)
    · rw [hlast, hframe.1] at hwhole
      exact hwhole

/-- `returnLacking_verifying_full` without the rejoin's exact form. -/
theorem returnLacking_verifying (st : Stepping) (hnd : (st.s.tasks.map (·.id)).Nodup)
    (hv : aTaskVerifies st.s.tasks = true) :
    ∃ L : List Task, (returnLacking st).s.tasks = L ∧ (returnLacking st).s.rows = st.s.rows ∧
      L.map (·.id) = st.s.tasks.map (·.id) ∧ (∀ j < st.s.tasks.length,
        (returnsLacking st.s (st.s.tasks.getD j default) = true →
          lastImplementation (st.s.tasks.getD j default) ≠ 0 →
          L.getD j default = verifyingHeld (st.s.tasks.getD j default)) ∧
        ((returnsLacking st.s (st.s.tasks.getD j default) = true ∨
            rejoinsUnread st.s (st.s.tasks.getD j default) = true) →
          L.getD j default = st.s.tasks.getD j default ∨ L.getD j default = verifyingHeld (st.s.tasks.getD j default)) ∧
        (returnsLacking st.s (st.s.tasks.getD j default) = false →
          rejoinsUnread st.s (st.s.tasks.getD j default) = false → L.getD j default = st.s.tasks.getD j default)) ∧
      ((returnLacking st).effects = st.effects ++ (verifyingForwardWrites st).1 ∧
        (returnLacking st).s.lastEffect = (verifyingForwardWrites st).2 ∧
        (returnLacking st).s.lastEffect = st.s.lastEffect + Int64.ofNat (verifyingForwardWrites st).1.length ∧
        returnLacking st = { st with
          s := { st.s with tasks := L, lastEffect := st.s.lastEffect + Int64.ofNat (verifyingForwardWrites st).1.length },
          effects := st.effects ++ (verifyingForwardWrites st).1 }) := by
  obtain ⟨L, hL, hrows, hids, hall, hframe⟩ := returnLacking_verifying_full st hnd hv
  exact ⟨L, hL, hrows, hids, fun j hj => ⟨(hall j hj).1, (hall j hj).2.2.1, (hall j hj).2.2.2⟩, hframe⟩

end SettleAttest

open SettleFrame SettleAttest

/--
One settle pass (`settlePass`) keeps the task ids and only adds effects. Where the plan attests
and the tree does not linger, `AttestRule` specifies each task's outcome and `SettleChain`
determines the whole pass. `SettleFixpoint.settle_repeats` describes the full repeated settle.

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
/-- info: 'Workflow.SettleAttest.entry_rows' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleAttest.entry_rows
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
