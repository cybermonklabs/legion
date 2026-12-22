import Cores.Workflow.ProofsAttest

/-!
# What a return of failed inputs does to the tasks: `returnAttested`'s `returnInputs`

`Proofs.lean` needs, of a failed report on an attesting plan, what `returnAttested` writes besides its
tells (`returnAttested_tells`, in `ProofsAttest.lean`): the reporting task waits for attestation at
the place it stood, every failed input that is revocable goes back to its last implementing step, and no
other task changes.

Of the effects, `returnInputStep_effects` accounts for each returned input: `enter`'s effects for it,
with the failure details written by `oweFailedFrom` from where `enter`'s effects start.
`LastReturnedOwe` says what that search must do: the input's last `owe_task` there, and no other
effect, carries them.

The loop finds each input with `taskIndex`, which answers index 0 on a miss, and `enter` writes at
`taskIndex` of the task it enters. So the proof first shows that every id `failedInputs` names under
`!implements t` is a task id of the state (`failedInputs_found`), and that the loop keeps the list of
ids, so each write lands on the task of that id.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-! ## `taskIndex` reads only the ids -/

def firstIndex (id : String) : List String → Option Nat
  | [] => none
  | x :: xs => if x == id then some 0 else (firstIndex id xs).map (· + 1)

theorem taskIndex_loop (id : String) : ∀ (ts : List Task) (i : Nat),
    (Id.run (forIn ts ((none : Option (Nat × Bool)), i) fun t __s =>
        if (t.id == id) = true then pure (ForInStep.done (some (__s.snd, true), __s.snd))
        else pure (ForInStep.yield (none, __s.snd + 1)))).fst =
      (firstIndex id (ts.map (·.id))).map fun k => (i + k, true)
  | [], _ => rfl
  | t :: ts, i => by
    rw [List.forIn_cons]
    by_cases h : (t.id == id) = true
    · simp [h, firstIndex]
    · have ih := taskIndex_loop id ts (i + 1)
      simp only [h, Bool.false_eq_true, ↓reduceIte, List.map_cons, firstIndex, pure_bind] at ih ⊢
      simp only [Id.run] at ih ⊢
      rw [ih]
      cases firstIndex id (ts.map (·.id)) <;> simp [Nat.add_assoc, Nat.add_comm 1]

theorem taskIndex_eq (tasks : List Task) (id : String) :
    taskIndex tasks id = ((firstIndex id (tasks.map (·.id))).map fun k => (k, true)).getD (0, false) := by
  unfold taskIndex
  simp only [Id.run_bind]
  rw [taskIndex_loop id tasks 0]
  cases firstIndex id (tasks.map (·.id)) <;> simp

theorem taskIndex_of_ids {a b : List Task} (id : String) (h : a.map (·.id) = b.map (·.id)) :
    taskIndex a id = taskIndex b id := by
  rw [taskIndex_eq, taskIndex_eq, h]

theorem firstIndex_spec (id : String) : ∀ (ids : List String), id ∈ ids →
    ∃ k, firstIndex id ids = some k ∧ ids[k]? = some id
  | [], h => absurd h (by simp)
  | x :: xs, h => by
    by_cases hx : (x == id) = true
    · exact ⟨0, by simp [firstIndex, hx], by simpa using (beq_iff_eq.mp hx)⟩
    · have hm : id ∈ xs := by
        rcases List.mem_cons.mp h with h | h
        · exact absurd (beq_iff_eq.mpr h.symm) hx
        · exact h
      obtain ⟨k, hk, hg⟩ := firstIndex_spec id xs hm
      exact ⟨k + 1, by simp [firstIndex, hx, hk], by simpa using hg⟩

theorem firstIndex_mem {id : String} : ∀ {ids : List String} {k : Nat},
    firstIndex id ids = some k → id ∈ ids
  | [], _, h => by simp [firstIndex] at h
  | x :: xs, _, h => by
    by_cases he : x = id
    · simp [he]
    · cases hx : firstIndex id xs with
      | none => simp [firstIndex, he, hx] at h
      | some k => exact List.mem_cons_of_mem _ (firstIndex_mem hx)

theorem taskIndex_found {tasks : List Task} {id : String} (h : id ∈ tasks.map (·.id)) :
    (taskIndex tasks id).2 = true ∧ (taskIndex tasks id).1 < tasks.length ∧
      (tasks.getD (taskIndex tasks id).1 default).id = id := by
  obtain ⟨k, hk, hg⟩ := firstIndex_spec id _ h
  rw [taskIndex_eq, hk]
  show true = true ∧ k < tasks.length ∧ (tasks.getD k default).id = id
  simp only [List.getElem?_map, Option.map_eq_some_iff] at hg
  obtain ⟨u, hu, rfl⟩ := hg
  have hlt : k < tasks.length := (List.getElem?_eq_some_iff.mp hu).1
  refine ⟨rfl, hlt, ?_⟩
  simp [List.getD_eq_getElem?_getD, hu]

theorem firstIndex_set_existing (id : String) : ∀ (ids : List String) (k : Nat),
    firstIndex id ids = some k → ids.set k id = ids
  | [], _, h => by simp [firstIndex] at h
  | x :: xs, k, h => by
    by_cases hx : (x == id) = true
    · simp only [firstIndex, hx, ↓reduceIte, Option.some.injEq] at h
      subst k
      simp [beq_iff_eq.mp hx]
    · cases hi : firstIndex id xs with
      | none => simp [firstIndex, hx, hi] at h
      | some n =>
        have hk : n + 1 = k := by simpa [firstIndex, hx, hi] using h
        subst k
        simp [firstIndex_set_existing id xs n hi]

theorem taskIndex_replace_first (tasks : List Task) (id : String) (t : Task) (ht : t.id = id) :
    (taskIndex (putTask tasks (taskIndex tasks id).1 t) id).1 = (taskIndex tasks id).1 := by
  cases hi : firstIndex id (tasks.map (·.id)) with
  | some k =>
    have hids : (putTask tasks (taskIndex tasks id).1 t).map (·.id) = tasks.map (·.id) := by
      simp only [putTask, List.map_set, ht, taskIndex_eq, hi, Option.map_some, Option.getD_some]
      exact firstIndex_set_existing id _ k hi
    rw [taskIndex_of_ids id hids]
  | none =>
    have hk : (taskIndex tasks id).1 = 0 := by simp [taskIndex_eq, hi]
    rw [hk]
    cases tasks with
    | nil => simp [putTask, taskIndex_eq, firstIndex]
    | cons a as => simp [putTask, taskIndex_eq, firstIndex, ht]

theorem taskIndex_replace_absent_coverage :
    let tasks := [{ (default : Task) with id := "other" }]
    let replacement := { (default : Task) with id := "new" }
    (taskIndex tasks "new") = (0, false) ∧
      (taskIndex (putTask tasks (taskIndex tasks "new").1 replacement) "new") = (0, true) := by
  decide

theorem getD_id_of_ids : ∀ {a b : List Task}, a.map (·.id) = b.map (·.id) → ∀ j,
    (a.getD j default).id = (b.getD j default).id
  | [], [], _, _ => rfl
  | [], _ :: _, h, _ => absurd h (by simp)
  | _ :: _, [], h, _ => absurd h (by simp)
  | x :: xs, y :: ys, h, j => by
    simp only [List.map_cons, List.cons.injEq] at h
    cases j with
    | zero => simpa using h.1
    | succ j => simpa using getD_id_of_ids h.2 j

theorem ids_set {a : List Task} {k : Nat} {u : Task} (h : u.id = (a.getD k default).id) :
    (a.set k u).map (·.id) = a.map (·.id) := by
  rw [List.map_set]
  by_cases hk : k < a.length
  · apply List.ext_getElem (by simp)
    intro n h1 h2
    simp only [List.getElem_set, List.getElem_map]
    split
    · subst_vars
      simp [h, List.getD_eq_getElem?_getD, hk]
    · rfl
  · simp only [List.length_map, Nat.not_lt] at hk ⊢
    exact List.set_eq_of_length_le (by simpa using hk)

theorem getD_set_ne {α : Type} [Inhabited α] {a : List α} {i j : Nat} {u : α} (h : i ≠ j) :
    (a.set i u).getD j default = a.getD j default := by
  simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne h]

theorem getD_set_self {α : Type} [Inhabited α] {a : List α} {i : Nat} {u : α} (h : i < a.length) :
    (a.set i u).getD i default = u := by
  simp [List.getD_eq_getElem?_getD, h]

/-! ## Every failed input is a task of the state -/

theorem implementationInputs_mem (tasks : List Task) (t : Task) :
    ∀ x ∈ implementationInputs tasks t, x ∈ tasks.map (·.id) := by
  unfold implementationInputs
  simp only [Id.run_bind]
  refine forIn_invariant_mem _ _ _ (fun (acc : List String) => ∀ x ∈ acc, x ∈ tasks.map (·.id)) ?_ ?_
  · simp
  intro u hu acc hacc
  split
  · intro x hx
    rcases List.mem_append.mp hx with hx | hx
    · exact hacc x hx
    · simp only [List.mem_singleton] at hx
      subst hx
      exact List.mem_map_of_mem hu
  · exact hacc

theorem taskOf_found_of_ids {a b : List Task} (h : a.map (·.id) = b.map (·.id)) (id : String) :
    (taskOf a id).2 = (taskOf b id).2 := by
  unfold taskOf
  rw [taskIndex_of_ids id h]
  cases taskIndex b id with
  | mk i ok => cases ok <;> rfl

theorem integrationAttestationTargets_congr {a b : List Task} {t u : Task}
    (hids : a.map (·.id) = b.map (·.id)) (hid : t.id = u.id)
    (ht : t.attestationTargets = u.attestationTargets)
    (hi : ∀ id, implements (taskOf a id).1 = implements (taskOf b id).1) :
    integrationAttestationTargets a t = integrationAttestationTargets b u := by
  have hf : addIntegrationTarget a u.id = addIntegrationTarget b u.id := by
    funext acc id
    simp only [addIntegrationTarget, taskOf_found_of_ids hids, hi]
  rw [integrationAttestationTargets, integrationAttestationTargets, hid, ht, hf]

/-- Only these entry numbers, in this order, can affect the entry seen by a report at the indexed step. -/
def runEntries (id : String) (place : Int64) (role : String) (runs : List Run) : List Int64 :=
  (runs.filter fun run => run.task == id && run.place == place && run.role == role).map (·.entry)

theorem entryRun_entry_eq {a b : List Run} {id : String} {place : Int64} {role : String}
    (h : runEntries id place role a = runEntries id place role b) :
    (entryRun a id place role).1.entry = (entryRun b id place role).1.entry := by
  let scan := fun (old : Run × Bool) (run : Run) =>
    if run.task == id && run.place == place && run.role == role && (!old.2 || run.entry > old.1.entry)
    then (run, true) else old
  let choose := fun (old : Int64 × Bool) (n : Int64) =>
    if !old.2 || n > old.1 then (n, true) else old
  let project := fun (old : Run × Bool) => (old.1.entry, old.2)
  have scan_eq (runs : List Run) (old : Run × Bool) :
      project (runs.foldl scan old) = (runEntries id place role runs).foldl choose (project old) := by
    induction runs generalizing old with
    | nil => rfl
    | cons x xs ih =>
      rw [List.foldl_cons, ih]
      unfold runEntries
      simp only [List.filter_cons, List.map_cons]
      by_cases hx : (x.task == id && x.place == place && x.role == role) = true
      · simp only [hx, ↓reduceIte, List.map_cons, List.foldl_cons, scan, choose, project, Bool.true_and]
        split <;> rfl
      · simp only [Bool.of_not_eq_true hx, Bool.false_and, Bool.false_eq_true, ↓reduceIte, scan]
  have select_eq (runs : List Run) (old : Run × Bool) :
      Id.run (forIn runs old fun run p =>
        if run.task == id && run.place == place && run.role == role && (!p.2 || run.entry > p.1.entry)
        then pure (.yield (run, true)) else pure (.yield p)) = runs.foldl scan old := by
    induction runs generalizing old with
    | nil => rfl
    | cons run runs ih =>
      rw [List.forIn_cons, List.foldl_cons]
      unfold scan
      split <;> simp only [Id.run_bind, Id.run_pure, ih]
      all_goals rfl
  have eq (runs : List Run) : project (entryRun runs id place role) =
      (runEntries id place role runs).foldl choose (project (default, false)) := by
    rw [← scan_eq, ← select_eq]
    rfl
  exact congrArg Prod.fst (calc
    project (entryRun a id place role) = _ := eq a
    _ = (runEntries id place role b).foldl choose (project (default, false)) := by rw [h]
    _ = project (entryRun b id place role) := (eq b).symm)

theorem runEntries_beforeWait (runs : List Run) (id : String) (place : Int64) (role : String) :
    runEntries id place role (runs.map fun run => { run with beforeWait := true }) =
      runEntries id place role runs := by
  induction runs with
  | nil => rfl
  | cons run runs ih =>
    unfold runEntries at ih ⊢
    simp only [List.map_cons, List.filter_cons]
    split <;> simp only [*, List.map_cons]

theorem runEntries_put_other (runs : List Run) (run : Run) (id : String) (place : Int64) (role : String)
    (hne : run.task ≠ id) : runEntries id place role (putRun runs run) = runEntries id place role runs := by
  let p := fun r : Run => r.task == id && r.place == place && r.role == role
  have hnew : p run = false := by simp [p, hne]
  have hset (l : List Run) (i : Nat) (h : p (l.getD i default) = false) :
      (l.set i run).filter p = l.filter p := by
    induction l generalizing i with
    | nil => rfl
    | cons x xs ih =>
      cases i with
      | zero => simp [List.set, hnew, show p x = false from h]
      | succ i =>
        have hx := ih i (show p (xs.getD i default) = false from h)
        simp only [List.set, List.filter_cons, hx]
  unfold runEntries
  change ((putRun runs run).filter p).map Run.entry = (runs.filter p).map Run.entry
  congr 1
  unfold putRun put
  let cmp := fun x y : Run => (compare x.task y.task).then <| (compare x.place y.place).then <|
    (compare x.role y.role).then (compare x.entry y.entry)
  have hf := @binarySearchFunc_found Run Run _ runs run cmp
  rcases he : binarySearchFunc runs run cmp with ⟨i, found⟩
  rw [he] at hf
  dsimp only
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.filter_append, List.filter_cons, hnew]
    rw [← List.filter_append, List.take_append_drop]
  · have htask := Std.LawfulEqOrd.eq_of_compare (Ordering.then_eq_eq.mp (hf rfl).2).1
    exact hset runs i (by simp [p, htask, hne])

private def entryFrameControl : List Run :=
  [{ (default : Run) with task := "t", place := 2, role := "tester", entry := 1 }]

example :
    let foreignRun := { (default : Run) with task := "u", place := 2, role := "tester", entry := 2 }
    let same := { foreignRun with task := "t" }
    (entryRun (putRun entryFrameControl foreignRun) "t" 2 "tester").1.entry = 1 ∧
      (entryRun (putRun entryFrameControl same) "t" 2 "tester").1.entry = 2 := by
  decide +kernel

theorem attestationWindow_line {t u : Task} (h : t.line = u.line) :
    attestationWindow t = attestationWindow u := by
  unfold attestationWindow lastImplementation
  rw [h]

theorem firstAttesting_of_line {t u : Task} (h : t.line = u.line) :
    firstAttesting t = firstAttesting u := by
  unfold firstAttesting
  rw [attestationWindow_line h]

/-- The guard reads the target's id and implementation flag, the evidence, and the entry number at the
current step. Moving a different task, or writing a non-entry field on a run, is not a new retry. -/
theorem attestedInputs_same_targets {a b : State} (ha : a.attests = b.attests)
    (hids : a.tasks.map (·.id) = b.tasks.map (·.id))
    (hi : ∀ id, implements (taskOf a.tasks id).1 = implements (taskOf b.tasks id).1)
    (t : Task) (p : Int64) : attestedInputs a t p = attestedInputs b t p := by
  unfold attestedInputs attestationTargets
  rw [ha, integrationAttestationTargets_congr hids rfl rfl hi]

theorem integrationAttestationTargets_selected {tasks : List Task} {t : Task} {id : String}
    (h : id ∈ integrationAttestationTargets tasks t) :
    id ∈ t.attestationTargets.getD [] ∧ id ≠ t.id ∧ (taskOf tasks id).2 = true ∧
      implements (taskOf tasks id).1 = true := by
  let listed := t.attestationTargets.getD []
  let P := fun x => x ∈ listed ∧ x ≠ t.id ∧ (taskOf tasks x).2 = true ∧ implements (taskOf tasks x).1 = true
  have walk (xs : List String) (hx : ∀ x ∈ xs, x ∈ listed) (acc : List String) (ha : ∀ x ∈ acc, P x) :
      ∀ x ∈ xs.foldl (addIntegrationTarget tasks t.id) acc, P x := by
    induction xs generalizing acc with
    | nil => exact ha
    | cons x xs ih =>
      rw [List.foldl_cons]
      apply ih (fun y hy => hx y (List.mem_cons_of_mem _ hy))
      intro y hy
      unfold addIntegrationTarget at hy
      dsimp only at hy
      split at hy
      · rename_i hkeep
        rcases List.mem_append.mp hy with hy | hy
        · exact ha y hy
        · have he := List.mem_singleton.mp hy
          subst y
          simp only [Bool.and_eq_true, bne_iff_ne] at hkeep
          exact ⟨hx x (by simp), hkeep.1.1.1, hkeep.1.2, hkeep.2⟩
      · exact ha y hy
  exact walk listed (fun _ hmem => hmem) [] (by simp) id h

theorem integrationAttestationTargets_mem {tasks : List Task} {t : Task} {id : String}
    (h : id ∈ integrationAttestationTargets tasks t) : id ∈ tasks.map (·.id) := by
  have hok := (integrationAttestationTargets_selected h).2.2.1
  unfold taskOf at hok
  rw [taskIndex_eq] at hok
  cases hi : firstIndex id (tasks.map (·.id)) with
  | none => simp [hi] at hok
  | some k => exact firstIndex_mem hi

theorem failedInputs_mem (s : State) (t : Task) (place entry : Int64) :
    ∀ x ∈ failedInputs s t place entry, x ∈ attestedInputs s t place := by
  unfold failedInputs
  simp only [Id.run_bind]
  refine forIn_invariant_mem _ _ _ (fun (acc : List String) => ∀ x ∈ acc, x ∈ attestedInputs s t place) ?_ ?_
  · simp
  intro id hid acc hacc
  split
  · intro x hx
    rcases List.mem_append.mp hx with hx | hx
    · exact hacc x hx
    · simp only [List.mem_singleton] at hx
      subst hx
      exact hid
  · exact hacc

theorem failedInputs_found {s : State} {t : Task} {place entry : Int64} (himp : implements t = false) :
    ∀ x ∈ failedInputs s t place entry, x ∈ s.tasks.map (·.id) := by
  intro x hx
  have ha := failedInputs_mem s t place entry x hx
  unfold attestedInputs at ha
  simp only [himp, Bool.false_and, Bool.false_eq_true, ↓reduceIte, attestationTargets] at ha
  repeat' split at ha
  all_goals first
    | exact absurd ha (by simp)
    | exact integrationAttestationTargets_mem ha

/-! ## What `enter` writes -/

theorem lastImplementation_line {a b : Task} (h : a.line = b.line) :
    lastImplementation a = lastImplementation b := by
  unfold lastImplementation
  rw [h]

/-- `p` is `st` with at most the task at `k` replaced by one of `t`'s id, place and line, the same
applied keys and `movedAt`, and effects appended. -/
def WriteShape (st p : Stepping) (k : Nat) (t : Task) : Prop :=
  p.s.applied = st.s.applied ∧ p.s.movedAt = st.s.movedAt ∧
    (p.s.tasks = st.s.tasks ∨
      ∃ u, p.s.tasks = st.s.tasks.set k u ∧ u.id = t.id ∧ u.«at» = t.«at» ∧ u.line = t.line) ∧
    ∃ m, p.effects = st.effects ++ m

theorem WriteShape.refl (st : Stepping) (k : Nat) (t : Task) : WriteShape st st k t :=
  ⟨rfl, rfl, Or.inl rfl, [], (List.append_nil _).symm⟩

theorem WriteShape.put {st : Stepping} {k : Nat} {t u : Task} {s' : State} (a : Core.Time)
    (ht : s'.tasks = putTask st.s.tasks k u) (ha : s'.applied = st.s.applied) (hm : s'.movedAt = st.s.movedAt)
    (hid : u.id = t.id) (hat : u.«at» = t.«at») (hl : u.line = t.line) :
    WriteShape st { s := s', effects := st.effects, «at» := a } k t :=
  ⟨ha, hm, Or.inr ⟨u, ht, hid, hat, hl⟩, [], (List.append_nil _).symm⟩

theorem WriteShape.upd {st q : Stepping} {k : Nat} {t : Task} {s' : State} (a : Core.Time)
    (h : WriteShape st q k t) (ht : s'.tasks = q.s.tasks) (ha : s'.applied = q.s.applied)
    (hm : s'.movedAt = q.s.movedAt) :
    WriteShape st { s := s', effects := q.effects, «at» := a } k t := by
  obtain ⟨h1, h2, h3, m, h4⟩ := h
  exact ⟨ha.trans h1, hm.trans h2, ht ▸ h3, m, h4⟩

theorem WriteShape.replace {st q : Stepping} {k : Nat} {t u : Task} {s' : State} (a : Core.Time)
    (h : WriteShape st q k t) (ht : s'.tasks = putTask q.s.tasks k u)
    (ha : s'.applied = q.s.applied) (hm : s'.movedAt = q.s.movedAt)
    (hid : u.id = t.id) (hat : u.«at» = t.«at») (hl : u.line = t.line) :
    WriteShape st { s := s', effects := q.effects, «at» := a } k t := by
  obtain ⟨h1, h2, h3, m, h4⟩ := h
  refine ⟨ha.trans h1, hm.trans h2, Or.inr ⟨u, ?_, hid, hat, hl⟩, m, h4⟩
  rw [ht]
  rcases h3 with h3 | ⟨v, h3, _, _, _⟩
  · rw [h3]
    rfl
  · rw [h3]
    simp [putTask, List.set_set]


theorem WriteShape.emit {st q : Stepping} {k : Nat} {t : Task} (e : Effect) (h : WriteShape st q k t) :
    WriteShape st (Workflow.emit q e).2 k t := by
  obtain ⟨h1, h2, h3, m, h4⟩ := h
  exact ⟨h1, h2, h3, m ++ [{ e with id := q.s.lastEffect + 1 }], by simp [Workflow.emit, h4]⟩

theorem WriteShape.tellEnded {st q : Stepping} {k : Nat} {t : Task} (e : Notice) (h : WriteShape st q k t) :
    WriteShape st (Workflow.tellEnded q e) k t := by
  unfold Workflow.tellEnded
  split
  · exact h.emit _
  · exact h

theorem WriteShape.owe {st q : Stepping} {k : Nat} {t : Task} (kind : EffectKind) (o : Owe)
    (h : WriteShape st q k t) : WriteShape st (Workflow.owe q kind o) k t := by
  unfold Workflow.owe
  exact WriteShape.upd _ ((h.emit _).emit _) rfl rfl rfl

theorem WriteShape.mootOwed {st q : Stepping} {k : Nat} {t : Task} (m : Owed → Bool) (by_ : Core.Withdrawal)
    (h : WriteShape st q k t) : WriteShape st (Workflow.mootOwed q m by_) k t := by
  rw [mootOwed_eq]
  obtain ⟨h1, h2, h3, n, h4⟩ := h
  exact ⟨h1, h2, h3, n ++ emitted (mootOf q.s.issue by_) q.s.lastEffect (q.s.owed.filter m), by simp [h4]⟩

theorem WriteShape.updOn {st q : Stepping} {k : Nat} {t : Task} {s' : State} (a : Core.Time)
    (ht : s'.tasks = q.s.tasks) (ha : s'.applied = q.s.applied) (hm : s'.movedAt = q.s.movedAt)
    (h : WriteShape st q k t) :
    WriteShape st { s := s', effects := q.effects, «at» := a } k t :=
  WriteShape.upd a h ht ha hm

theorem WriteShape.append {st q : Stepping} {k : Nat} {t : Task} {s' : State} (a : Core.Time) (m : List Effect)
    (h : WriteShape st q k t) (ht : s'.tasks = q.s.tasks) (ha : s'.applied = q.s.applied)
    (hm : s'.movedAt = q.s.movedAt) :
    WriteShape st { s := s', effects := q.effects ++ m, «at» := a } k t := by
  obtain ⟨h1, h2, h3, m0, h4⟩ := h
  exact ⟨ha.trans h1, hm.trans h2, ht ▸ h3, m0 ++ m, by rw [h4, List.append_assoc]⟩

theorem WriteShape.forgetRunningAgent {st q : Stepping} {k : Nat} {t : Task} (task : String)
    (h : WriteShape st q k t) : WriteShape st (Workflow.forgetRunningAgent q task) k t := by
  obtain ⟨ra, hr⟩ := forgetRunningAgent_eq q task
  rw [hr]
  exact WriteShape.upd _ h rfl rfl rfl

theorem WriteShape.rememberRunningAgent {st q : Stepping} {k : Nat} {t : Task} (u : Task) (step : LineStep)
    (claim : String) (h : WriteShape st q k t) : WriteShape st (Workflow.rememberRunningAgent q u step claim) k t := by
  obtain ⟨ra, hr⟩ := rememberRunningAgent_eq q u step claim
  rw [hr]
  exact WriteShape.upd _ h rfl rfl rfl

theorem WriteShape.rememberHeldRetroAgent {st q : Stepping} {k : Nat} {t : Task} (task : String)
    (h : WriteShape st q k t) : WriteShape st (Workflow.rememberHeldRetroAgent q task) k t := by
  obtain ⟨ra, hr⟩ := rememberHeldRetroAgent_eq q task
  rw [hr]
  exact WriteShape.upd _ h rfl rfl rfl

theorem WriteShape.mootAgentTask {st q : Stepping} {k : Nat} {t : Task} (task : String) (by_ : Core.Withdrawal)
    (h : WriteShape st q k t) : WriteShape st (Workflow.mootAgentTask q task by_) k t := by
  obtain ⟨ws, L, m, hr⟩ := mootAgentTask_eq q task by_
  rw [hr]
  exact WriteShape.append _ m h rfl rfl rfl

open Lean Elab Tactic in
/-- Fails unless the goal is `WriteShape` of a `Stepping.mk` literal. `WriteShape.updOn` unifies with
any state through structure eta, and would rewrite a state that is not a literal into itself
forever. -/
elab "guard_literal_state" : tactic => do
  let goal := (← instantiateMVars (← getMainTarget)).consumeMData
  unless goal.isAppOfArity ``Workflow.WriteShape 4 &&
      (goal.getArg! 1).isAppOfArity ``Workflow.Stepping.mk 3 do
    throwError "guard_literal_state: the state is not a `Stepping.mk` literal"

/-- Closes `WriteShape st p k t` where `p` is `base`'s state, or a record update or a task write of a
state it reaches, after emits, notices, owes and moots. Each rule matches its function by name: a
rule that unfolded the step's definitions to match would compare the state's sorted lists by
evaluation. A record update that keeps the tasks is tried before a task write, whose `rfl` would
unfold the updated state at default transparency. -/
macro "write_shape" base:term : tactic => `(tactic| repeat (first
  | with_reducible exact $base
  | with_reducible apply WriteShape.emit
  | with_reducible apply WriteShape.tellEnded
  | with_reducible apply WriteShape.owe
  | with_reducible apply WriteShape.mootOwed
  | with_reducible apply WriteShape.forgetRunningAgent
  | with_reducible apply WriteShape.rememberRunningAgent
  | with_reducible apply WriteShape.rememberHeldRetroAgent
  | with_reducible apply WriteShape.mootAgentTask
  | ((with_reducible apply WriteShape.put) <;> rfl)
  | (guard_literal_state; with_reducible refine WriteShape.updOn _ rfl rfl rfl ?_)
  | (refine WriteShape.replace _ ?_ rfl rfl rfl rfl rfl rfl)
  | (refine WriteShape.upd _ $base ?_ ?_ ?_ <;> rfl)))

theorem holdRetro_shape (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (ended : Notice) :
    WriteShape st (holdRetro st ti t hold ended) ti t := by
  unfold holdRetro
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals try simp only [Id.run_pure]
  all_goals write_shape WriteShape.refl st ti t

theorem awaitChildren_shape (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice) :
    WriteShape st (awaitChildren st ti t mb c ended) ti t := by
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals try simp only [Id.run_pure]
  all_goals write_shape WriteShape.refl st ti t

theorem holdsStart_shape (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice) :
    WriteShape st (holdsStart st t mb c ended).2 (taskIndex st.s.tasks t.id).1 t := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals try simp only [Id.run_pure]
  all_goals first
    | exact holdRetro_shape _ _ _ _ _
    | exact awaitChildren_shape _ _ _ _ _ _
    | write_shape WriteShape.refl st (taskIndex st.s.tasks t.id).1 t

/-- What `enter st t` writes: at most the task at `taskIndex` of `t`'s id, which keeps `t`'s id,
place and line. -/
def EnterShape (st p : Stepping) (t : Task) : Prop :=
  WriteShape st p (taskIndex st.s.tasks t.id).1 t

theorem EnterShape.index {st p : Stepping} {t : Task} (h : EnterShape st p t) :
    (taskIndex p.s.tasks t.id).1 = (taskIndex st.s.tasks t.id).1 := by
  obtain ⟨_, _, ht, _⟩ := h
  rcases ht with ht | ⟨u, ht, hu, _, _⟩
  · rw [ht]
  · rw [ht]
    exact taskIndex_replace_first st.s.tasks t.id u hu

/-- Stated at `WriteShape`, not `EnterShape`, so `with_reducible apply` can try it on every branch of
`enter`: at `EnterShape` the match would unfold `takeMerge` against each branch that is not it. -/
theorem WriteShape.takeMerge {st q : Stepping} {t : Task}
    (h : WriteShape st q (taskIndex st.s.tasks t.id).1 t) (step : LineStep) (claim : String) (ended : Notice) :
    WriteShape st (Workflow.takeMerge q t step claim ended) (taskIndex st.s.tasks t.id).1 t := by
  have hi := EnterShape.index (t := t) h
  unfold Workflow.takeMerge
  simp only [Id.run_bind, Id.run_pure]
  rw [hi]
  write_shape h


theorem mootAgentTask_s_tasks (q : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask q task by_).s.tasks = q.s.tasks := by
  obtain ⟨ws, L, m, h⟩ := mootAgentTask_eq q task by_
  rw [h]

theorem WriteShape.waitAgent {st q : Stepping} {t : Task}
    (h : WriteShape st q (taskIndex st.s.tasks t.id).1 t) (step : LineStep) (start : Owe) (since : Core.Time) :
    WriteShape st (Workflow.waitAgent q t step start since) (taskIndex st.s.tasks t.id).1 t := by
  have hi := EnterShape.index (t := t) h
  have hm := WriteShape.mootAgentTask t.id Core.EntrySuperseded h
  have hi' : (taskIndex (Workflow.mootAgentTask q t.id Core.EntrySuperseded).s.tasks t.id).1 =
      (taskIndex st.s.tasks t.id).1 := by
    rw [mootAgentTask_s_tasks, hi]
  unfold Workflow.waitAgent
  simp only [Id.run_bind, Id.run_pure]
  apply WriteShape.emit
  refine WriteShape.replace (u := { t with wait := WaitAgent }) _ (WriteShape.upd _ (hm.emit _) rfl rfl rfl) ?_
    rfl rfl rfl rfl rfl
  simp only [putTask, emit_eq]
  rw [hi']

/-- `q` kept the task at `k` to `t`'s id, place and line, so does any state written from it. -/
theorem WriteShape.getD {st q : Stepping} {k : Nat} {t : Task} (h : WriteShape st q k t)
    (hput : (st.s.tasks.getD k default).id = t.id ∧ (st.s.tasks.getD k default).«at» = t.«at» ∧
      (st.s.tasks.getD k default).line = t.line) :
    (q.s.tasks.getD k default).id = t.id ∧ (q.s.tasks.getD k default).«at» = t.«at» ∧
      (q.s.tasks.getD k default).line = t.line := by
  obtain ⟨-, -, h3, -⟩ := h
  rcases h3 with h3 | ⟨u, h3, hu1, hu2, hu3⟩
  · rw [h3]
    exact hput
  · rw [h3]
    by_cases hk : k < st.s.tasks.length
    · rw [getD_set_self hk]
      exact ⟨hu1, hu2, hu3⟩
    · rw [List.set_eq_of_length_le (by omega)]
      exact hput

theorem WriteShape.compose {st q p : Stepping} {k : Nat} {t u : Task} (h1 : WriteShape st q k t)
    (h2 : WriteShape q p k u) (hu : u.id = t.id ∧ u.«at» = t.«at» ∧ u.line = t.line) : WriteShape st p k t := by
  obtain ⟨a1, b1, c1, m1, e1⟩ := h1
  obtain ⟨a2, b2, c2, m2, e2⟩ := h2
  refine ⟨a2.trans a1, b2.trans b1, ?_, m1 ++ m2, by rw [e2, e1, List.append_assoc]⟩
  rcases c2 with c2 | ⟨v, c2, hv1, hv2, hv3⟩
  · rw [c2]
    exact c1
  · refine Or.inr ⟨v, ?_, hv1.trans hu.1, hv2.trans hu.2.1, hv3.trans hu.2.2⟩
    rw [c2]
    rcases c1 with c1 | ⟨w, c1, -, -, -⟩
    · rw [c1]
    · rw [c1, List.set_set]

/-- `enter` holds the start, writing `t` at its index, or then enters the task it reloads from that index. -/
theorem enter_parts (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) :
    ∃ st' : Stepping, WriteShape st st' (taskIndex st.s.tasks t.id).1 t ∧
      (taskIndex st'.s.tasks t.id).1 = (taskIndex st.s.tasks t.id).1 ∧
      (WriteShape st (enter st t mb c reason ended) (taskIndex st.s.tasks t.id).1 t ∨
        WriteShape st' (enter st t mb c reason ended)
          (taskIndex st'.s.tasks (st'.s.tasks.getD (taskIndex st'.s.tasks t.id).1 default).id).1
          (st'.s.tasks.getD (taskIndex st'.s.tasks t.id).1 default)) := by
  obtain ⟨ra, hf⟩ := forgetRunningAgent_eq st t.id
  have h : WriteShape st (holdsStart (forgetRunningAgent st t.id) t mb c ended).2 (taskIndex st.s.tasks t.id).1 t := by
    rw [hf]
    exact holdsStart_shape _ t mb c ended
  unfold enter
  simp only [Id.run_bind, Id.run_pure]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c ended = r at h ⊢
  have hidx := EnterShape.index h
  obtain ⟨b, st'⟩ := r
  refine ⟨st', h, hidx, ?_⟩
  cases b <;> dsimp only at h hidx ⊢
  · simp only [Bool.false_eq_true, ↓reduceIte]
    right
    generalize st'.s.tasks.getD (taskIndex st'.s.tasks t.id).1 default = t'
    have h0 := WriteShape.refl st' (taskIndex st'.s.tasks t'.id).1 t'
    by_cases haccept : ((stepAt t' t'.«at»).1.phase == Accepting) = true
    · rw [ite_eq_left haccept]
      dsimp only [Id.run, pure]
      write_shape h0
    · rw [ite_eq_right haccept]
      by_cases hbusy : agentBusy st'.s t' (stepAt t' t'.«at»).1 (claimOf st'.s t' t'.«at») = true
      · rw [ite_eq_left hbusy]
        dsimp only [Id.run, pure]
        split <;>
        · apply WriteShape.tellEnded
          apply WriteShape.waitAgent
          write_shape h0
      · rw [ite_eq_right hbusy]
        unfold enterReady
        simp only [Bool.not_false, ↓reduceIte, ite_true]
        dsimp only [Id.run, pure, bind]
        repeat' split
        all_goals try simp only [Id.run_pure]
        all_goals first
          | (with_reducible apply WriteShape.takeMerge; write_shape h0)
          | write_shape h0
  · simp only [ite_true]
    left
    exact WriteShape.rememberHeldRetroAgent _ h

/-- What `enter` keeps whatever the task at `t`'s index: the applied keys and `movedAt`, its effects appended. -/
theorem enter_append (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) :
    (enter st t mb c reason ended).s.applied = st.s.applied ∧ (enter st t mb c reason ended).s.movedAt = st.s.movedAt ∧
      ∃ m, (enter st t mb c reason ended).effects = st.effects ++ m := by
  obtain ⟨st', h1, -, h2 | h2⟩ := enter_parts st t mb c reason ended
  · obtain ⟨a, b, -, m, e⟩ := h2
    exact ⟨a, b, m, e⟩
  · obtain ⟨a1, b1, -, m1, e1⟩ := h1
    obtain ⟨a2, b2, -, m2, e2⟩ := h2
    exact ⟨a2.trans a1, b2.trans b1, m1 ++ m2, by rw [e2, e1, List.append_assoc]⟩

/-- What `enter st t` writes, where the task at `t`'s index already has `t`'s id, place and line (each caller puts
`t` there first): at most that task, with them kept. -/
theorem enter_shape (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hput : (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).id = t.id ∧
      (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).«at» = t.«at» ∧
      (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).line = t.line) :
    EnterShape st (enter st t mb c reason ended) t := by
  obtain ⟨st', h1, hidx, h2 | h2⟩ := enter_parts st t mb c reason ended
  · exact h2
  · have hu := WriteShape.getD h1 hput
    rw [hidx] at h2
    rw [hu.1, hidx] at h2
    exact WriteShape.compose h1 h2 hu

/-! ## `enter` keeps whether the plan attests -/

theorem emit_attests (q : Stepping) (e : Effect) : (emit q e).2.s.attests = q.s.attests := rfl

theorem owe_attests (q : Stepping) (kind : EffectKind) (o : Owe) : (owe q kind o).s.attests = q.s.attests :=
  rfl

theorem tellEnded_attests (q : Stepping) (ended : Notice) : (tellEnded q ended).s.attests = q.s.attests := by
  unfold tellEnded
  split <;> rfl

theorem mootOwed_attests (q : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed q m by_).s.attests = q.s.attests := by
  simp only [mootOwed_eq]

theorem takeMerge_attests (q : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    (takeMerge q t step claim ended).s.attests = q.s.attests := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals simp only [emit_attests, tellEnded_attests]

theorem holdsStart_attests (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice) :
    (holdsStart st t mb c ended).2.s.attests = st.s.attests := by
  unfold holdsStart holdRetro awaitChildren
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first
    | rfl
    | simp only [Id.run_pure, emit_attests, tellEnded_attests]

theorem forgetRunningAgent_attests (q : Stepping) (task : String) :
    (forgetRunningAgent q task).s.attests = q.s.attests := by
  obtain ⟨ra, h⟩ := forgetRunningAgent_eq q task
  rw [h]

theorem rememberRunningAgent_attests (q : Stepping) (u : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent q u step claim).s.attests = q.s.attests := by
  obtain ⟨ra, h⟩ := rememberRunningAgent_eq q u step claim
  rw [h]

theorem rememberHeldRetroAgent_attests (q : Stepping) (task : String) :
    (rememberHeldRetroAgent q task).s.attests = q.s.attests := by
  obtain ⟨ra, h⟩ := rememberHeldRetroAgent_eq q task
  rw [h]

theorem mootAgentTask_attests (q : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask q task by_).s.attests = q.s.attests := by
  obtain ⟨ws, L, m, h⟩ := mootAgentTask_eq q task by_
  rw [h]

theorem waitAgent_attests (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    (waitAgent q t step start since).s.attests = q.s.attests := by
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, emit_attests, mootAgentTask_attests]

set_option backward.split false in
theorem enterReady_attests (q : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (fromAgent : Bool) (failed : FailedInput) :
    (enterReady q t step claim mb c reason n fromAgent failed).s.attests = q.s.attests := by
  unfold enterReady
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals simp only [Id.run, pure, bind, emit_attests, tellEnded_attests, takeMerge_attests, owe_attests,
    mootOwed_attests, mootAgentTask_attests, rememberRunningAgent_attests]

set_option backward.split false in
theorem enter_attests (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    (enter st t mb c reason n).s.attests = st.s.attests := by
  have h := holdsStart_attests (forgetRunningAgent st t.id) t mb c n
  rw [forgetRunningAgent_attests] at h
  unfold enter
  simp only [Id.run_bind, Id.run_pure]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c n = r at h ⊢
  obtain ⟨b, st'⟩ := r
  cases b <;> dsimp only [Id.run, pure, bind] at h ⊢
  · rw [← h]
    simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals simp only [Id.run, pure, bind, emit_attests, tellEnded_attests, takeMerge_attests, owe_attests,
      mootOwed_attests, waitAgent_attests, enterReady_attests]
  · simp only [↓reduceIte, ite_true]
    rw [rememberHeldRetroAgent_attests]
    exact h
theorem runs_tellEnded (st : Stepping) (ended : Notice) : (tellEnded st ended).s.runs = st.s.runs := by
  unfold tellEnded
  split <;> rfl

theorem runs_takeMerge (st : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    (takeMerge st t step claim ended).s.runs = st.s.runs := by
  unfold takeMerge
  dsimp only [Id.run, pure, bind]
  rcases entryRun st.s.runs t.id t.«at» step.role with ⟨run, hr⟩
  rcases taskIndex st.s.tasks t.id with ⟨i, hi⟩
  exact runs_tellEnded _ _
theorem runEntries_holdsStart (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice)
    (id : String) (place : Int64) (role : String) :
    runEntries id place role (holdsStart st t mb c ended).2.s.runs = runEntries id place role st.s.runs := by
  unfold holdsStart
  dsimp only [Id.run, pure, bind]
  split
  · unfold holdRetro
    dsimp only [Id.run, pure, bind]
    repeat' split
    all_goals first | rfl | rw [runs_tellEnded]
  · split
    · unfold awaitChildren
      dsimp only [Id.run, pure, bind]
      split <;> first | rfl | exact runEntries_beforeWait _ _ _ _
    · split <;> rfl

theorem runs_waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    (waitAgent st t step start since).s.runs = st.s.runs := by
  unfold waitAgent
  dsimp only [Id.run, pure, bind]
  obtain ⟨_, _, _, he⟩ := mootAgentTask_eq st t.id Core.EntrySuperseded
  rw [he]

theorem runEntries_enterReady_other (st : Stepping) (t : Task) (step : LineStep) (claim reason : String)
    (mb : Bool) (c : Handoff) (n : Notice) (fromAgent : Bool) (failed : FailedInput) {x : String} (hx : t.id ≠ x)
    (p : Int64) (r : String) :
    runEntries x p r (enterReady st t step claim mb c reason n fromAgent failed).s.runs =
      runEntries x p r st.s.runs := by
  have hmoot (q : Stepping) : (mootAgentTask q t.id Core.EntrySuperseded).s.runs = q.s.runs := by
    obtain ⟨_, _, _, h⟩ := mootAgentTask_eq q t.id Core.EntrySuperseded
    rw [h]
  have hremember (q : Stepping) : (rememberRunningAgent q t step claim).s.runs = q.s.runs := by
    obtain ⟨_, h⟩ := rememberRunningAgent_eq q t step claim
    rw [h]
  have hmootOwed (q : Stepping) (p : Owed → Bool) (why : Core.Withdrawal) :
      (mootOwed q p why).s.runs = q.s.runs := by rw [mootOwed_eq]
  unfold enterReady
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals simp only [Id.run, pure, bind, show ∀ q e, (emit q e).2.s.runs = q.s.runs from fun _ _ => rfl,
    show ∀ q k o, (owe q k o).s.runs = q.s.runs from fun _ _ _ => rfl,
    runs_takeMerge, runs_tellEnded, hremember, hmoot, hmootOwed]
  all_goals first | rfl | exact runEntries_put_other _ _ _ _ _ hx

theorem runEntries_enter_other (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) {id : String} (hne : t.id ≠ id) (p : Int64) (r : String)
    (hget : (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).id = t.id ∧
      (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).«at» = t.«at» ∧
      (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).line = t.line) :
    runEntries id p r (enter st t mb c reason ended).s.runs = runEntries id p r st.s.runs := by
  let F := forgetRunningAgent st t.id
  obtain ⟨_, hF⟩ := forgetRunningAgent_eq st t.id
  have hR := runEntries_holdsStart F t mb c ended id p r
  have hshape : EnterShape st (holdsStart F t mb c ended).2 t := by
    unfold F
    rw [hF]
    exact holdsStart_shape _ _ _ _ _
  have hindex := EnterShape.index hshape
  have htask := WriteShape.getD hshape hget
  unfold enter
  dsimp only [Id.run, pure, bind]
  generalize he : holdsStart F t mb c ended = result at hR hindex htask
  have h : holdsStart (forgetRunningAgent st t.id) t mb c ended = result := he
  rw [h]
  obtain ⟨held, out⟩ := result
  have hreads : runEntries id p r out.s.runs = runEntries id p r st.s.runs := by
    exact hR.trans (by unfold F; rw [hF])
  have hne' : (out.s.tasks.getD (taskIndex out.s.tasks t.id).1 default).id ≠ id := by
    rw [hindex, htask.1]
    exact hne
  cases held <;> dsimp only
  · simp only [Bool.false_eq_true, ↓reduceIte]
    split
    · rw [runs_tellEnded, runEntries_put_other _ _ _ _ _ hne']
      exact hreads
    · split
      · rw [runs_tellEnded, runs_waitAgent]
        repeat' split
        all_goals rw [mootOwed_eq]
        all_goals exact hreads
      · exact (runEntries_enterReady_other _ _ _ _ _ _ _ _ _ _ hne' p r).trans hreads
  · simp only [↓reduceIte]
    obtain ⟨_, hremember⟩ := rememberHeldRetroAgent_eq out t.id
    rw [hremember]
    exact hreads

/-! ## One pass of the loop that returns the failed inputs -/

theorem waitAttestation_shape (st : Stepping) (ti : Nat) (hi : ti < st.s.tasks.length) :
    (waitAttestation st ti).s.applied = st.s.applied ∧ (waitAttestation st ti).s.movedAt = st.s.movedAt ∧
    (∃ l, (waitAttestation st ti).effects = st.effects ++ l) ∧
    (waitAttestation st ti).s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    ((waitAttestation st ti).s.tasks.getD ti default).wait = WaitAttestation ∧
    ((waitAttestation st ti).s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» ∧
    ∀ j, j ≠ ti → (waitAttestation st ti).s.tasks.getD j default = st.s.tasks.getD j default := by
  obtain ⟨ra, hw⟩ := waitAttestation_spec st ti
  rw [hw]
  split
  · refine ⟨rfl, rfl, ⟨_, rfl⟩, ids_set rfl, ?_, ?_, fun j hj => getD_set_ne (Ne.symm hj)⟩
    · simp only [putTask, getD_set_self hi]
    · simp only [putTask, getD_set_self hi]
  · rename_i h
    refine ⟨rfl, rfl, ⟨[], by simp⟩, rfl, ?_, rfl, fun _ _ => rfl⟩
    simpa using h

/-- What one pass that returns the failed input `id` writes: the task at `k` becomes one of `id`'s
id, at the last implementing place of the task that stood there, on the same line. -/
def ReturnStep (q r : Stepping) (k : Nat) (id : String) : Prop :=
  r.s.applied = q.s.applied ∧ r.s.movedAt = q.s.movedAt ∧ (∃ m, r.effects = q.effects ++ m) ∧
    ∃ w, r.s.tasks = q.s.tasks.set k w ∧ w.id = id ∧
      w.«at» = lastImplementation (q.s.tasks.getD k default) ∧ w.line = (q.s.tasks.getD k default).line

theorem ReturnStep.keep {q r : Stepping} {k j : Nat} {id : String}
    (h : ReturnStep q r k id) (hne : k ≠ j) :
    r.s.tasks.getD j default = q.s.tasks.getD j default := by
  obtain ⟨_, _, _, w, hw, _⟩ := h
  rw [hw, getD_set_ne hne]

theorem ReturnStep.emits {q X : Stepping} {k : Nat} {id : String} (l : List Effect) (h : ReturnStep q X k id) :
    ReturnStep q (Id.run (forIn l X fun e p => pure (ForInStep.yield (emit p e).2))) k id := by
  refine forIn_invariant l X _ (fun p => ReturnStep q p k id) h ?_
  intro e p hp
  show ReturnStep q (emit p e).2 k id
  obtain ⟨h1, h2, ⟨m, h3⟩, h4⟩ := hp
  exact ⟨h1, h2, ⟨m ++ [{ e with id := p.s.lastEffect + 1 }], by simp [emit, h3]⟩, h4⟩

/-- A pass that returns `id` from the stepping its leaving (`leftFrom`) wrote returns it from the stepping before: the
leaving writes only Owed, LastEffect and the moots it appends. -/
theorem ReturnStep.of_left {q r : Stepping} {k : Nat} {id : String} {ow : List Owed} {L : Core.EffectID}
    {m : List Effect}
    (h : ReturnStep { q with s := { q.s with owed := ow, lastEffect := L }, effects := q.effects ++ m } r k id) :
    ReturnStep q r k id := by
  obtain ⟨h1, h2, ⟨m', h3⟩, h4⟩ := h
  exact ⟨h1, h2, ⟨m ++ m', by rw [h3, List.append_assoc]⟩, h4⟩

theorem returnStep_shape {q : Stepping} {id : String} (hfound : id ∈ q.s.tasks.map (·.id)) (input : Task)
    (c : Handoff) (why : FailedInput)
    (hid : input.id = (q.s.tasks.getD (taskIndex q.s.tasks id).1 default).id)
    (hat : input.«at» = lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default))
    (hl : input.line = (q.s.tasks.getD (taskIndex q.s.tasks id).1 default).line) :
    let p := enter { q with s.tasks := putTask q.s.tasks (taskIndex q.s.tasks id).1 input } input true c "" default
    let X : Stepping := { p with effects := oweFailedFrom p.effects q.effects.length id why }
    ReturnStep q (markAgentWait X q.effects.length id why) (taskIndex q.s.tasks id).1 id := by
  intro p X
  obtain ⟨-, hlt, hgid⟩ := taskIndex_found hfound
  obtain ⟨wsm, hwm⟩ := markAgentWait_eq X q.effects.length id why
  rw [hwm]
  have hidx : (taskIndex (putTask q.s.tasks (taskIndex q.s.tasks id).1 input) input.id).1 =
      (taskIndex q.s.tasks id).1 := by
    rw [hid, hgid]
    exact taskIndex_replace_first q.s.tasks id input (hid.trans hgid)
  have hput : ((putTask q.s.tasks (taskIndex q.s.tasks id).1 input).getD
        (taskIndex (putTask q.s.tasks (taskIndex q.s.tasks id).1 input) input.id).1 default).id = input.id ∧
      ((putTask q.s.tasks (taskIndex q.s.tasks id).1 input).getD
        (taskIndex (putTask q.s.tasks (taskIndex q.s.tasks id).1 input) input.id).1 default).«at» = input.«at» ∧
      ((putTask q.s.tasks (taskIndex q.s.tasks id).1 input).getD
        (taskIndex (putTask q.s.tasks (taskIndex q.s.tasks id).1 input) input.id).1 default).line = input.line := by
    rw [hidx, putTask, getD_set_self hlt]
    exact ⟨rfl, rfl, rfl⟩
  obtain ⟨ha, hm, ht, m1, he⟩ := enter_shape { q with s.tasks := putTask q.s.tasks (taskIndex q.s.tasks id).1 input }
    input true c "" default hput
  obtain ⟨m, hm'⟩ := oweFailedFrom_prefix
    (enter { q with s.tasks := putTask q.s.tasks (taskIndex q.s.tasks id).1 input } input true c "" default).effects
    q.effects.length id why
  refine ⟨ha, hm, ⟨m, ?_⟩, ?_⟩
  · show oweFailedFrom _ _ _ _ = _
    rw [hm', he]
    simp
  · rcases ht with ht | ⟨u, ht, hu, hua, hul⟩
    · exact ⟨input, ht, hid.trans hgid, hat, hl⟩
    · refine ⟨u, ?_, hu.trans (hid.trans hgid), hua.trans hat, hul.trans hl⟩
      rw [ht]
      show (putTask q.s.tasks _ input).set _ u = _
      rw [hidx, putTask, List.set_set]

/-! ## The return -/

/-- What the loop keeps from its start `ts`: the applied keys, `movedAt`, the ids, every task whose
id is none of `L`, and the effects so far. -/
def ReturnShape (st : Stepping) (ts : List Task) (L : List String) (q : Stepping) : Prop :=
  q.s.applied = st.s.applied ∧ q.s.movedAt = st.s.movedAt ∧ q.s.tasks.map (·.id) = ts.map (·.id) ∧
    (∀ j, (∀ id ∈ L, (ts.getD j default).id ≠ id) → q.s.tasks.getD j default = ts.getD j default) ∧
    ∃ m, q.effects = st.effects ++ m

theorem returnShape_step {st q r : Stepping} {ts : List Task} {L : List String} {id : String}
    (hq : ReturnShape st ts L q) (hL : id ∈ L) (hf : id ∈ ts.map (·.id))
    (hr : ReturnStep q r (taskIndex q.s.tasks id).1 id) : ReturnShape st ts L r := by
  obtain ⟨qa, qm, qids, qo, m0, qe⟩ := hq
  obtain ⟨ra, rm, ⟨m1, re⟩, w, rt, wid, -, -⟩ := hr
  have hfq : id ∈ q.s.tasks.map (·.id) := qids ▸ hf
  obtain ⟨-, -, hgid⟩ := taskIndex_found hfq
  refine ⟨ra.trans qa, rm.trans qm, ?_, ?_, m0 ++ m1, by rw [re, qe, List.append_assoc]⟩
  · rw [rt, ids_set (wid.trans hgid.symm), qids]
  · intro j hj
    have hne : (taskIndex q.s.tasks id).1 ≠ j := by
      intro hij
      apply hj id hL
      rw [← hij, ← getD_id_of_ids qids]
      exact hgid
    rw [rt, getD_set_ne hne]
    exact qo j hj

/-- The loop starts where the tells leave the state: they write no task. -/
theorem returnTells_shape (st : Stepping) (ti : Nat) (t : Task) (l L : List String) (hi : ti < st.s.tasks.length) :
    ReturnShape st (waitAttestation st ti).s.tasks L (Id.run (forIn l (waitAttestation st ti) fun id p =>
      pure (ForInStep.yield (tellInputHead p id
        (evidenceOf p.s.evidence id t.id t.«at»).1.sourceHead "failed"
        (evidenceOf p.s.evidence id t.id t.«at»).1.readHead)))) := by
  obtain ⟨wa, wm, ⟨l0, we⟩, -, -, -, -⟩ := waitAttestation_shape st ti hi
  obtain ⟨ht, hap, -, -, hmv, -, m, hm, -⟩ := returnAttested_tells (waitAttestation st ti) t l
  exact ⟨hap.trans wa, hmv.trans wm, congrArg (List.map (·.id)) ht, fun j _ => congrArg (·.getD j default) ht,
    l0 ++ m, hm.trans (by rw [we, List.append_assoc])⟩

theorem returns_of_shape {st q : Stepping} {ti : Nat} {L : List String} (hi : ti < st.s.tasks.length)
    (hti : q.s.tasks.getD ti default = (waitAttestation st ti).s.tasks.getD ti default)
    (h : ReturnShape st (waitAttestation st ti).s.tasks L q) :
    q.s.applied = st.s.applied ∧ q.s.movedAt = st.s.movedAt ∧ q.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    (q.s.tasks.getD ti default).wait = WaitAttestation ∧
    (q.s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» ∧
    (∀ j, j ≠ ti → (∀ id ∈ L, (st.s.tasks.getD j default).id ≠ id) →
      q.s.tasks.getD j default = st.s.tasks.getD j default) ∧
    ∃ m, q.effects = st.effects ++ m := by
  obtain ⟨-, -, -, wids, wwait, wat, wj⟩ := waitAttestation_shape st ti hi
  obtain ⟨qa, qm, qids, qo, qe⟩ := h
  refine ⟨qa, qm, qids.trans wids, hti ▸ wwait, hti ▸ wat, ?_, qe⟩
  intro j hj hL
  rw [qo j fun id hid => by rw [wj j hj]; exact hL id hid, wj j hj]

/-- The two guards `returnAttested` passes on a non-implementing task whose step attests inputs, one
of which failed. -/
theorem returnAttested_guards {st : Stepping} {ti : Nat} (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
      (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry ≠ []) :
    (!st.s.attests || implements (st.s.tasks.getD ti default) ||
      (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = false ∧
    ((failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
      (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry).length == 0) =
      false := by
  have hl : ((attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) =
      false := by
    simp only [beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff]
    exact hin
  refine ⟨by simp only [ha, himp, hl, Bool.not_true, Bool.or_self, Bool.false_or], ?_⟩
  simp only [beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff]
  exact hf

theorem returnShape_keep {st q r : Stepping} {ts : List Task} {L : List String} {id : String} {ti : Nat}
    {T : Task} (hq : ReturnShape st ts L q ∧ q.s.tasks.getD ti default = T) (hL : id ∈ L)
    (hf : id ∈ ts.map (·.id)) (hne : (taskIndex q.s.tasks id).1 ≠ ti)
    (hr : ReturnStep q r (taskIndex q.s.tasks id).1 id) : ReturnShape st ts L r ∧ r.s.tasks.getD ti default = T :=
  ⟨returnShape_step hq.1 hL hf hr, (ReturnStep.keep hr hne).trans hq.2⟩

abbrev failedFor (st : Stepping) (ti : Nat) : List String :=
  let t := st.s.tasks.getD ti default
  failedInputs st.s t t.«at» (entryRun st.s.runs t.id t.«at» (stepAt t t.«at»).1.role).1.entry

/-- The failed inputs of the task at `ti` whose failed head the tasks that need them are told: each failed input whose
work is not on main (`onMain`), as `returnAttested` reads it after the task waits for attestation (main's
`returnable`, `workflow/attestation.go:427-436` at cybermonklabs/legion#9982's 22fa0ba1). -/
abbrev toldFor (st : Stepping) (ti : Nat) : List String :=
  (failedFor st ti).filter fun id => !onMain (taskOf (waitAttestation st ti).s.tasks id).1

def failedTells (st : Stepping) (t : Task) (l : List String) : Stepping :=
  Id.run (forIn l st fun id p => pure (ForInStep.yield (tellInputHead p id
    (evidenceOf p.s.evidence id t.id t.«at»).1.sourceHead "failed"
    (evidenceOf p.s.evidence id t.id t.«at»).1.readHead)))

abbrev ownFailure (st : Stepping) (ti : Nat) : Bool :=
  (failedFor st ti).headD "" == (st.s.tasks.getD ti default).id

abbrev failedExternalFor (st : Stepping) (ti : Nat) : List String :=
  if ownFailure st ti then (failedFor st ti).drop 1 else failedFor st ti

theorem failedFor_ready {st : Stepping} {ti : Nat} (h : failedFor st ti ≠ []) :
    st.s.attests = true ∧ (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true := by
  obtain ⟨id, ids, he⟩ := List.exists_cons_of_ne_nil h
  have hm : id ∈ failedFor st ti := by rw [he]; simp
  have hm := failedInputs_mem _ _ _ _ id hm
  unfold attestedInputs at hm
  rcases ha : st.s.attests with _ | _ <;> try simp [ha] at hm
  refine ⟨rfl, ?_⟩
  rcases hs : stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» with ⟨step, ok⟩
  rcases hw : attestationWindow (st.s.tasks.getD ti default) with ⟨first, last⟩
  cases ok <;> simp_all

theorem attesting_of_input {s : State} {t : Task} {p : Int64} {id : String}
    (h : id ∈ attestedInputs s t p) : (stepAt t p).1.attests = true := by
  cases hf : (stepAt t p).1.attests
  · rcases he : stepAt t p with ⟨step, ok⟩
    rcases hw : attestationWindow t with ⟨first, last⟩
    simp only [he] at hf
    simp [attestedInputs, he, hw, hf] at h
  · rfl

theorem hasAttester_of_input {s : State} {t : Task} {p : Int64} {id : String}
    (h : id ∈ attestedInputs s t p) : t.line.any (·.attests) = true := by
  have ha := attesting_of_input h
  have hm : (stepAt t p).1 ∈ t.line := by
    unfold stepAt at ha ⊢
    split at ha
    · exact absurd ha (by decide)
    · rename_i hc
      simp only [hc, Bool.false_eq_true, ↓reduceIte]
      rw [List.getD_eq_getElem?_getD] at ha ⊢
      rcases he : t.line[(p - 1).toNatClampNeg]? with _ | step
      · rw [he] at ha
        exact absurd ha (by decide)
      · rw [Option.getD_some]
        exact List.mem_of_getElem? he
  exact List.any_eq_true.mpr ⟨_, hm, ha⟩

theorem attestedInputs_target_mem {s : State} {t : Task} {p : Int64} {id : String}
    (h : id ∈ attestedInputs s t p) : id ∈ attestationTargets s.tasks t := by
  unfold attestedInputs at h
  split at h
  · simp at h
  · rcases hs : stepAt t p with ⟨step, ok⟩
    rcases hw : attestationWindow t with ⟨first, last⟩
    simp only [hs, hw] at h
    split at h
    · simp at h
    · split at h
      · exact h
      · unfold attestationTargets
        split
        · exact List.mem_cons_of_mem _ h
        · exact h

theorem failedExternalFor_found {st : Stepping} {ti : Nat} (hf : failedFor st ti ≠ []) :
    ∀ id ∈ failedExternalFor st ti, id ∈ st.s.tasks.map (·.id) := by
  have hlt : ti < st.s.tasks.length := by
    refine Nat.lt_of_not_le fun hn => ?_
    have hok := (failedFor_ready hf).2
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hn] at hok
    exact absurd hok (by decide)
  intro id hm
  have hm' : id ∈ failedFor st ti := by
    unfold failedExternalFor at hm
    split at hm
    · exact List.mem_of_mem_drop hm
    · exact hm
  have htarget := attestedInputs_target_mem (failedInputs_mem _ _ _ _ _ hm')
  unfold attestationTargets at htarget
  split at htarget
  · rcases List.mem_cons.mp htarget with rfl | htarget
    · apply List.mem_map_of_mem
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlt, Option.getD_some]
      exact List.getElem_mem hlt
    · exact integrationAttestationTargets_mem htarget
  · exact integrationAttestationTargets_mem htarget

theorem forIn_congr_body {α β : Type} (l : List α) (init : β) {f g : α → β → Id (ForInStep β)}
    (h : ∀ a b, f a b = g a b) : forIn l init f = forIn l init g := by
  have hfg : f = g := funext fun a => funext fun b => h a b
  rw [hfg]
def failedEvidence (s : State) (t : Task) (place entry : Int64) (id : String) : Bool :=
  let (a, ok) := evidenceOf s.evidence id t.id place
  ok && a.verdict == VerdictFail && a.entry == entry && a.attempt == t.joinAttempt

theorem failedInputs_eq_filter (s : State) (t : Task) (place entry : Int64) :
    failedInputs s t place entry = (attestedInputs s t place).filter (failedEvidence s t place entry) := by
  let p := failedEvidence s t place entry
  have walk (xs : List String) (acc : List String) :
      Id.run (forIn xs acc fun id xs => pure (.yield (if p id then xs ++ [id] else xs))) =
        acc ++ xs.filter p := by
    induction xs generalizing acc with
    | nil => simp
    | cons x xs ih =>
      simp only [List.forIn_cons, Id.run_bind, Id.run_pure]
      rw [ih]
      cases hp : p x <;> simp [hp, List.filter_cons, List.append_assoc]
  unfold failedInputs
  simp only [Id.run_bind]
  rw [← List.nil_append ((attestedInputs s t place).filter _), ← walk]
  refine congrArg Id.run (forIn_congr_body _ _ fun id a => ?_)
  unfold p failedEvidence
  cases evidenceOf s.evidence id t.id place
  split <;> rfl

theorem retriesListedInput_congr {a b : State} (t : Task) (role : String)
    (hids : attestedInputs a t t.«at» = attestedInputs b t t.«at»)
    (hevidence : a.evidence = b.evidence)
    (hentry : (entryRun a.runs t.id t.«at» role).1.entry =
      (entryRun b.runs t.id t.«at» role).1.entry) :
    retriesListedInput a t role = retriesListedInput b t role := by
  unfold retriesListedInput
  change (!(t.attestationTargets.getD []).isEmpty && implements t && !onMain t &&
    (failedInputs a t t.«at» (entryRun a.runs t.id t.«at» role).1.entry).any (fun id => id != t.id)) =
    (!(t.attestationTargets.getD []).isEmpty && implements t && !onMain t &&
      (failedInputs b t t.«at» (entryRun b.runs t.id t.«at» role).1.entry).any (fun id => id != t.id))
  rw [hentry, failedInputs_eq_filter, failedInputs_eq_filter, hids]
  simp only [failedEvidence, hevidence]

theorem failedExternalFor_ne_own (st : Stepping) (ti : Nat) (id : String)
    (hm : id ∈ failedExternalFor st ti) : id ≠ (st.s.tasks.getD ti default).id := by
  let t := st.s.tasks.getD ti default
  let entry := (entryRun st.s.runs t.id t.«at» (stepAt t t.«at»).1.role).1.entry
  let listed := integrationAttestationTargets st.s.tasks t
  have hn : ∀ x ∈ listed.filter (failedEvidence st.s t t.«at» entry), x ≠ t.id :=
    fun x hx => (integrationAttestationTargets_selected (List.mem_filter.mp hx).1).2.1
  have hshape : attestedInputs st.s t t.«at» = [] ∨ attestedInputs st.s t t.«at» = listed ∨
      attestedInputs st.s t t.«at» = t.id :: listed := by
    unfold attestedInputs attestationTargets
    rcases stepAt t t.«at» with ⟨step, ok⟩
    rcases attestationWindow t with ⟨first, last⟩
    repeat' split
    all_goals first | exact Or.inl rfl | exact Or.inr (Or.inl rfl) | exact Or.inr (Or.inr rfl)
  change id ∈ (if ((failedFor st ti).headD "" == t.id) then (failedFor st ti).drop 1 else failedFor st ti) at hm
  change id ∈ (if ((failedInputs st.s t t.«at» entry).headD "" == t.id)
    then (failedInputs st.s t t.«at» entry).drop 1 else failedInputs st.s t t.«at» entry) at hm
  rw [failedInputs_eq_filter] at hm
  rcases hshape with h | h | h
  · simp [h] at hm
  · rw [h] at hm
    split at hm
    · exact hn id (List.mem_of_mem_drop hm)
    · exact hn id hm
  · rw [h, List.filter_cons] at hm
    split at hm
    · simp at hm
      exact (integrationAttestationTargets_selected hm.1).2.1
    · split at hm
      · exact hn id (List.mem_of_mem_drop hm)
      · exact hn id hm

theorem ownFailure_false_of_nonimplementing {st : Stepping} {ti : Nat}
    (hi : implements (st.s.tasks.getD ti default) = false) (h : failedFor st ti ≠ []) :
    ownFailure st ti = false := by
  obtain ⟨id, ids, he⟩ := List.exists_cons_of_ne_nil h
  have hm : id ∈ failedFor st ti := by rw [he]; simp
  have htarget := attestedInputs_target_mem (failedInputs_mem _ _ _ _ id hm)
  have hm' : id ∈ integrationAttestationTargets st.s.tasks (st.s.tasks.getD ti default) := by
    simpa only [attestationTargets, hi, Bool.false_eq_true, ↓reduceIte] using htarget
  change ((failedFor st ti).headD "" == (st.s.tasks.getD ti default).id) = false
  rw [he]
  exact beq_eq_false_iff_ne.mpr (integrationAttestationTargets_selected hm').2.1

abbrev waitingAfterFailure (st : Stepping) (ti : Nat) : Stepping :=
  if !ownFailure st ti then waitAttestation st ti else st

def afterFailureTells (st : Stepping) (ti : Nat) : Stepping :=
  let w := waitingAfterFailure st ti
  failedTells w (st.s.tasks.getD ti default)
    ((failedExternalFor st ti).filter fun id => !onMain (taskOf w.s.tasks id).1)

/-- The step keeps the input writes even when its own work also failed. -/
theorem returnAttested_step (st : Stepping) (ti : Nat) (carried : Handoff) :
    let t := st.s.tasks.getD ti default
    let step := stepAt t t.«at»
    let row := rowAt st.s.rows t.id t.«at» step.1.role
    returnAttested st ti carried =
      if !step.2 then (false, st)
      else if (failedFor st ti).length == 0 then (false, st)
      else (!ownFailure st ti,
        if aTaskVerifies st.s.tasks then holdInputs (afterFailureTells st ti) (failedExternalFor st ti)
        else returnInputs (afterFailureTells st ti) (failedExternalFor st ti)
          { (default : FailedInput) with task := t.id, place := t.«at», reviewHead := row.decision.head, reviewBody := row.decision.body } carried) := by
  unfold returnAttested afterFailureTells failedTells waitingAfterFailure failedExternalFor ownFailure failedFor
  dsimp only [Id.run, pure, bind]
  let t := st.s.tasks.getD ti default
  by_cases hok : (stepAt t t.«at»).2 = true
  · simp only [show (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true from hok,
      Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    split
    · rfl
    · split <;> rfl
  · simp only [show (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = false from
      Bool.of_not_eq_true hok, Bool.not_false, ↓reduceIte]

theorem returnAttested_of_failed (st : Stepping) (ti : Nat) (c : Handoff) (hf : failedFor st ti ≠ []) :
    let t := st.s.tasks.getD ti default
    let row := rowAt st.s.rows t.id t.«at» (stepAt t t.«at»).1.role
    returnAttested st ti c =
      (!ownFailure st ti,
        if aTaskVerifies st.s.tasks then holdInputs (afterFailureTells st ti) (failedExternalFor st ti)
        else returnInputs (afterFailureTells st ti) (failedExternalFor st ti)
          { (default : FailedInput) with task := t.id, place := t.«at», reviewHead := row.decision.head, reviewBody := row.decision.body } c) := by
  have hok := (failedFor_ready hf).2
  have hn : ((failedFor st ti).length == 0) = false := by simpa using hf
  have hs := returnAttested_step st ti c
  simpa only [hok, hn, Bool.not_true, Bool.false_eq_true, ↓reduceIte] using hs

theorem returnAttested_nonimplementing (st : Stepping) (ti : Nat) (c : Handoff)
    (hi : implements (st.s.tasks.getD ti default) = false) (hf : failedFor st ti ≠ []) :
    (returnAttested st ti c).1 = true := by
  rw [returnAttested_of_failed st ti c hf]
  simp only [ownFailure_false_of_nonimplementing hi hf, Bool.not_false]

theorem afterFailureTells_nonimplementing (st : Stepping) (ti : Nat)
    (hi : implements (st.s.tasks.getD ti default) = false) (hf : failedFor st ti ≠ []) :
    afterFailureTells st ti = failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti) := by
  simp only [afterFailureTells, waitingAfterFailure, failedExternalFor, ownFailure_false_of_nonimplementing hi hf,
    Bool.not_false, Bool.false_eq_true, ↓reduceIte]

/-- The failed input `id` moved back to its last implementing place. -/
def returnedInput (s : State) (id : String) : Task :=
  let input := s.tasks.getD (taskIndex s.tasks id).1 default
  { clearAttestationReplay input with «at» := lastImplementation input, state := TaskRunning, wait := "", pass := input.pass + 1 }

theorem clearAttestationReplay_id (t : Task) : (clearAttestationReplay t).id = t.id := by
  unfold clearAttestationReplay
  dsimp only
  rcases binarySearchFunc t.joinedInputs (attestationReplayKey t.id) (fun x key => compare x.key key) with ⟨i, found⟩
  cases found <;> rfl

theorem clearAttestationReplay_line (t : Task) : (clearAttestationReplay t).line = t.line := by
  unfold clearAttestationReplay
  dsimp only
  rcases binarySearchFunc t.joinedInputs (attestationReplayKey t.id) (fun x key => compare x.key key) with ⟨i, found⟩
  cases found <;> rfl

theorem clearAttestationReplay_pass (t : Task) : (clearAttestationReplay t).pass = t.pass := by
  unfold clearAttestationReplay
  dsimp only
  rcases binarySearchFunc t.joinedInputs (attestationReplayKey t.id) (fun x key => compare x.key key) with ⟨i, found⟩
  cases found <;> rfl

/-- Replay can only keep the row or remove its replay marker. -/
theorem fallbackReplayNext_task (s : State) (t : Task) :
    (fallbackReplayNext s t).2.2 = t ∨ (fallbackReplayNext s t).2.2 = clearAttestationReplay t := by
  unfold fallbackReplayNext
  simp only [Id.run_bind, Id.run_pure]
  split
  · exact Or.inl rfl
  split
  · exact Or.inr rfl
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  generalize hLoop : Id.run (forIn _ _ _) = result
  have h : ∀ x ∈ result, x.2.2 = t := by
    rw [← hLoop]
    refine forIn_invariant _ _ _ (fun r => ∀ x ∈ r, x.2.2 = t) (by simp) ?_
    intro i old hOld
    dsimp only
    split
    · simp
    · exact hOld
  cases result with
  | none => exact Or.inr rfl
  | some x => exact Or.inl (h x (by simp))

theorem fallbackReplayNext_id (s : State) (t : Task) :
    (fallbackReplayNext s t).2.2.id = t.id := by
  rcases fallbackReplayNext_task s t with h | h
  · rw [h]
  · rw [h, clearAttestationReplay_id]

def returnWhy (s : State) (t : Task) (row : Row) (id : String) : FailedInput :=
  { task := t.id, place := t.«at», input := id,
    head := (s.tasks.getD (taskIndex s.tasks id).1 default).passedHead,
    reviewHead := row.decision.head, reviewBody := row.decision.body }

/-- One pass of `returnInputs`' loop for the failed input `id`: an input that is not revocable (its steps did not
pass, or its work is on main by its own pull request) or has no implementing place stays; else it returns as
`returnInput` returns it. -/
def returnInputStep (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String) : Stepping :=
  let input := st.s.tasks.getD (taskIndex st.s.tasks id).1 default
  if !revocable input || lastImplementation input == 0 then st
  else
    let q := leftFrom st input (lastImplementation input)
    let moved := returnedInput st.s id
    let p := enter { q with s.tasks := putTask q.s.tasks (taskIndex st.s.tasks id).1 moved } moved true
      carried "" default
    markAgentWait { p with effects := oweFailedFrom p.effects q.effects.length id (returnWhy st.s t row id) }
      q.effects.length id (returnWhy st.s t row id)

def returnInputTrace (st : Stepping) (t : Task) (row : Row) (carried : Handoff) :
    List String → List (String × List Effect × List Effect) × Stepping
  | [] => ([], st)
  | id :: ids =>
    let next := returnInputStep st t row carried id
    let rest := returnInputTrace next t row carried ids
    ((id, st.effects, next.effects) :: rest.1, rest.2)

theorem returnInputTrace_inputs (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (ids : List String) :
    ((returnInputTrace st t row carried ids).1.map Prod.fst) = ids := by
  induction ids generalizing st with
  | nil => rfl
  | cons id ids ih => simp [returnInputTrace, ih]

theorem returnInputTrace_loop (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (ids : List String) :
    (returnInputTrace st t row carried ids).2 =
      Id.run (forIn ids st fun id p =>
        pure (ForInStep.yield (returnInputStep p t row carried id))) := by
  induction ids generalizing st with
  | nil => rfl
  | cons id ids ih => simp [returnInputTrace, List.forIn_cons, ih]

/-- Each input's effects before its pass are the previous input's after, from the first state's to
the last's. -/
theorem returnInputTrace_chain (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (ids : List String) :
    (returnInputTrace st t row carried ids).1.map (·.2.1) ++
        [(returnInputTrace st t row carried ids).2.effects] =
      st.effects :: (returnInputTrace st t row carried ids).1.map (·.2.2) := by
  induction ids generalizing st with
  | nil => rfl
  | cons id ids ih => simp only [returnInputTrace, List.map_cons, List.cons_append, ih]

theorem returnInputStep_skipped (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String)
    (h : (!revocable (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ||
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) == 0) = true) :
    returnInputStep st t row carried id = st := by
  simp only [returnInputStep, Id.run_bind, Id.run_pure, h, ↓reduceIte]

theorem returnInputStep_moved (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String)
    (h : (!revocable (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ||
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) == 0) = false) :
    returnInputStep st t row carried id =
      let q := leftFrom st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default)
        (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default))
      let moved := returnedInput st.s id
      let p := enter { q with s.tasks := putTask q.s.tasks (taskIndex st.s.tasks id).1 moved } moved true
        carried "" default
      markAgentWait { p with effects := oweFailedFrom p.effects q.effects.length id (returnWhy st.s t row id) }
        q.effects.length id (returnWhy st.s t row id) := by
  simp only [returnInputStep, h, Bool.false_eq_true, ↓reduceIte]


/-- The copy's `returnInput` of a revocable input is `returnInputStep`'s return of it. -/
theorem returnInput_returnInputStep (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String)
    (h : (!revocable (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ||
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) == 0) = false) :
    returnInput st id (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default))
        (returnWhy st.s t row id) carried =
      returnInputStep st t row carried id := by
  rw [returnInputStep_moved st t row carried id h]
  unfold returnInput returnedInput
  simp only [Id.run_bind, Id.run_pure, markAgentWait, markStep, clearAttestationReplay_pass]

/-- The return of the task `id` to its last implementing place, carrying `why`, as `returnInputStep` writes a return:
the withdrawal of the place it leaves, the entry of the moved task, the failure written into its owe, then the search
for its start. The settle's last pass (`returnLacking`) returns each task so. -/
def returnMoved (st : Stepping) (id : String) (why : FailedInput) : Stepping :=
  let q := leftFrom st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default)
    (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default))
  let moved := returnedInput st.s id
  let p := enter { q with s.tasks := putTask q.s.tasks (taskIndex st.s.tasks id).1 moved } moved true default ""
    default
  markAgentWait { p with effects := oweFailedFrom p.effects q.effects.length id why } q.effects.length id why

theorem returnInput_moved (st : Stepping) (id : String) (why : FailedInput) :
    returnInput st id (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default)) why default =
      returnMoved st id why := by
  unfold returnInput returnMoved returnedInput
  simp only [Id.run_bind, Id.run_pure, markAgentWait, markStep, clearAttestationReplay_pass]

theorem returnMoved_shape (st : Stepping) {id : String} (why : FailedInput) (hf : id ∈ st.s.tasks.map (·.id)) :
    ReturnStep st (returnMoved st id why) (taskIndex st.s.tasks id).1 id := by
  unfold returnMoved
  obtain ⟨ow, L, m, hL, -⟩ := leftFrom_eq st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default)
    (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default))
  simp only [hL]
  refine ReturnStep.of_left (ow := ow) (L := L) (m := m) ?_
  exact returnStep_shape (q := { st with s := { st.s with owed := ow, lastEffect := L }, effects := st.effects ++ m })
    hf (returnedInput st.s id) default why (clearAttestationReplay_id _) rfl (clearAttestationReplay_line _)

/-- The task `returnLacking`'s pass over `t` reads in the stepping `p`: the one of `t`'s id. -/
abbrev lackingTask (p : Stepping) (t : Task) : Task := p.s.tasks.getD (taskIndex p.s.tasks t.id).1 default

/-- The read of whether only merges of main lead from `head` to the head the task's own pull request holds
(`readForward`): nothing where the step asked it already, else one effect of its kind. -/
theorem readForward_eq (st : Stepping) (t : Task) (head : String) :
    readForward st t head = st ∨ ∃ f : Effect, readForward st t head = (emit st f).2 ∧ f.kind = EffectReadForward := by
  unfold readForward
  dsimp only
  split
  · exact Or.inl rfl
  · exact Or.inr ⟨_, rfl, rfl⟩

/-- A property every emit keeps, `readForward` keeps. -/
theorem readForward_of {P : Stepping → Prop} {st : Stepping} (h : P st)
    (he : ∀ f : Effect, f.kind = EffectReadForward → P (emit st f).2) (t : Task) (head : String) :
    P (readForward st t head) := by
  rcases readForward_eq st t head with e | ⟨f, e, hk⟩
  · rw [e]; exact h
  · rw [e]; exact he f hk

/-- `readForward` writes no task. -/
theorem readForward_tasks (st : Stepping) (t : Task) (head : String) :
    (readForward st t head).s.tasks = st.s.tasks :=
  readForward_of (P := fun x => x.s.tasks = st.s.tasks) rfl (fun _ _ => rfl) t head

/-- `readForward` writes no row. -/
theorem readForward_rows (st : Stepping) (t : Task) (head : String) :
    (readForward st t head).s.rows = st.s.rows :=
  readForward_of (P := fun x => x.s.rows = st.s.rows) rfl (fun _ _ => rfl) t head

/-- One pass of `returnLacking`'s loop: the task `t` returned by `returnMoved` where the pass returns it and it has an
implementing place, or held by `waitVerifying` when a task of `s0` verifies; else rejoined by `rejoinAttester` where
its line is nonempty, which also holds the task while another verifies; else, where its pass waits for the read of
whether only merges of main lead from its head to its pull request's head (`forwardWaits`), that read is asked
(`readForward`). An empty line cannot be rejoined, so it may ask the read. -/
def lackingStep (s0 : State) (t : Task) (p : Stepping) : Stepping :=
  if (returnsLacking s0 t && lastImplementation (lackingTask p t) != 0) = true then
    if aTaskVerifies s0.tasks = true then waitVerifying p (taskIndex p.s.tasks t.id).1
    else returnMoved p t.id (lackingWhy s0 t (lackingTask p t))
  else if (rejoinsUnread s0 t && !(lackingTask p t).line.isEmpty) = true then rejoinAttester p (taskIndex p.s.tasks t.id).1
  else if (forwardWaits s0 t).2 = true then readForward p t (forwardWaits s0 t).1
  else p

theorem returnLacking_eq (st : Stepping) :
    returnLacking st = if (!st.s.attests || st.s.lingers) = true then st
      else Id.run (forIn st.s.tasks st fun t p => pure (ForInStep.yield (lackingStep st.s t p))) := by
  unfold returnLacking
  simp only [Id.run_bind, Id.run_pure]
  split
  · rfl
  · refine congrArg Id.run (forIn_congr_body _ _ fun t p => ?_)
    unfold lackingStep
    split
    · split
      · rfl
      · rw [← returnInput_moved]
    · split
      · rfl
      · split <;> rfl

theorem returnInputs_trace (st : Stepping) (t : Task) (row : Row) (c : Handoff) (ids : List String) :
    returnInputs st ids { (default : FailedInput) with task := t.id, place := t.«at», reviewHead := row.decision.head, reviewBody := row.decision.body } c =
      (returnInputTrace st t row c ids).2 := by
  unfold returnInputs
  simp only [Id.run_pure, Id.run_bind]
  rw [returnInputTrace_loop]
  refine congrArg Id.run (forIn_congr_body _ _ fun id p => ?_)
  by_cases hc : ((!revocable (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) ||
      lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) == 0) = true
  · rw [returnInputStep_skipped p _ _ _ id hc]
    simp only [hc, ↓reduceIte]
  · rw [← returnInput_returnInputStep p _ _ _ id (Bool.of_not_eq_true hc)]
    simp only [hc, Bool.false_eq_true, ↓reduceIte]
    rfl

theorem returnAttested_external_trace (st : Stepping) (ti : Nat) (c : Handoff)
    (hf : failedFor st ti ≠ []) (hv : aTaskVerifies st.s.tasks = false) :
    let t := st.s.tasks.getD ti default
    let row := rowAt st.s.rows t.id t.«at» (stepAt t t.«at»).1.role
    (returnAttested st ti c).2 = (returnInputTrace (afterFailureTells st ti) t row c (failedExternalFor st ti)).2 := by
  rw [returnAttested_of_failed st ti c hf]
  simp only [hv, Bool.false_eq_true, ↓reduceIte]
  apply returnInputs_trace

/-- The return of the failed inputs, where some input failed and no task verifies, is their returns in turn after the
tells of the inputs not on main (`toldFor`). While a task verifies the inputs are held instead
(`returnAttested_held_trace`). -/
theorem returnAttested_input_trace (st : Stepping) (ti : Nat) (carried : Handoff)
    (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedFor st ti ≠ []) (hv : aTaskVerifies st.s.tasks = false) :
    let t := st.s.tasks.getD ti default
    let row := rowAt st.s.rows t.id t.«at» (stepAt t t.«at»).1.role
    let first := failedTells (waitAttestation st ti) t (toldFor st ti)
    (returnAttested st ti carried).2 =
      (returnInputTrace first t row carried (failedFor st ti)).2 := by
  rw [returnAttested_external_trace st ti carried hf hv, afterFailureTells_nonimplementing st ti himp hf]
  simp only [failedExternalFor, ownFailure_false_of_nonimplementing himp hf, Bool.false_eq_true, ↓reduceIte]

/-- **The hold of the failed inputs**: where some input failed and a task verifies, the failure leaves the task waiting
for its attestation after the tells, and each failed input `returnInputs` would return stays where it stands
(`holdInputs`): nothing returns an input while a task verifies (LEGION's rule and ruling (a)). -/
theorem returnAttested_held_trace (st : Stepping) (ti : Nat) (carried : Handoff)
    (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedFor st ti ≠ []) (hv : aTaskVerifies st.s.tasks = true) :
    (returnAttested st ti carried).2 =
      holdInputs (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti))
        (failedFor st ti) := by
  rw [returnAttested_of_failed st ti carried hf, afterFailureTells_nonimplementing st ti himp hf]
  simp only [failedExternalFor, ownFailure_false_of_nonimplementing himp hf, hv, Bool.false_eq_true, ↓reduceIte]

/-- A property every hold of one task keeps (`waitVerifying`) holds of the hold of the inputs: it writes nothing else. -/
theorem holdInputs_inv (P : Stepping → Prop) (hw : ∀ x ti, P x → P (waitVerifying x ti)) :
    ∀ (ids : List String) (st : Stepping), P st → P (holdInputs st ids)
  | [], _, h => h
  | _ :: ids, st, h => by
    unfold holdInputs
    exact holdInputs_inv P hw ids _ (by split <;> first | exact h | exact hw _ _ h)

theorem returnAttested_inv (P : Stepping → Prop) {st : Stepping} {ti : Nat} {c : Handoff}
    (h : P st) (hw : failedFor st ti ≠ [] → P (waitAttestation st ti))
    (ht : ∀ q id head text readHead, P q → P (tellInputHead q id head text readHead))
    (hh : ∀ q i, P q → P (waitVerifying q i))
    (hr : ∀ q t row id, P q → P (returnInputStep q t row c id)) :
    P (returnAttested st ti c).2 := by
  by_cases hf : failedFor st ti = []
  · rw [returnAttested_no_external_failure st ti c (Or.inl hf)]
    exact h
  have hk : P (waitingAfterFailure st ti) := by
    unfold waitingAfterFailure
    split
    · exact hw hf
    · exact h
  have htells : P (afterFailureTells st ti) := by
    unfold afterFailureTells failedTells
    exact forIn_invariant_mem _ _ _ P hk fun _ _ _ hp => ht _ _ _ _ _ hp
  cases hv : aTaskVerifies st.s.tasks
  · rw [returnAttested_external_trace st ti c hf hv, returnInputTrace_loop]
    exact forIn_invariant_mem _ _ _ P htells fun _ _ _ hp => hr _ _ _ _ hp
  · rw [returnAttested_of_failed st ti c hf]
    simp only [hv, ↓reduceIte]
    exact holdInputs_inv P hh _ _ htells

/-- The hold of the inputs keeps every task's id, state and place, and every field a return reads but the tasks. -/
theorem holdInputs_frame (st : Stepping) (ids : List String) :
    (holdInputs st ids).s.tasks.map idStatePlace = st.s.tasks.map idStatePlace ∧
      (holdInputs st ids).s.applied = st.s.applied ∧ (holdInputs st ids).s.movedAt = st.s.movedAt ∧
      (holdInputs st ids).effects = st.effects :=
  holdInputs_inv (fun q => q.s.tasks.map idStatePlace = st.s.tasks.map idStatePlace ∧ q.s.applied = st.s.applied ∧
      q.s.movedAt = st.s.movedAt ∧ q.effects = st.effects)
    (fun x ti ⟨h1, h2, h3, h4⟩ => by
      obtain ⟨e1, e2, e3, e4⟩ := waitVerifying_frame x ti
      exact ⟨e1.trans h1, e2.trans h2, e3.trans h3, e4.trans h4⟩)
    ids st ⟨rfl, rfl, rfl, rfl⟩


private theorem returnedInput_keeps (s : State) (id : String) :
    (returnedInput s id).id = (s.tasks.getD (taskIndex s.tasks id).1 default).id ∧
      (returnedInput s id).«at» = lastImplementation (s.tasks.getD (taskIndex s.tasks id).1 default) ∧
      (returnedInput s id).line = (s.tasks.getD (taskIndex s.tasks id).1 default).line :=
  ⟨clearAttestationReplay_id _, rfl, clearAttestationReplay_line _⟩

/-- The return's proofs reason about `returnInputStep`, not `returnAttested`'s unfolded loop body:
unifying `returnStep_shape` with that body unfolds `oweFailedFrom` and `enter`, about a minute a use. -/
private theorem returnInputStep_returnStep {q : Stepping} {id : String} (hfound : id ∈ q.s.tasks.map (·.id))
    (t : Task) (row : Row) (carried : Handoff)
    (hmove : (!revocable (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) ||
      lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) == 0) = false) :
    ReturnStep q (returnInputStep q t row carried id) (taskIndex q.s.tasks id).1 id := by
  obtain ⟨hid, hat, hl⟩ := returnedInput_keeps q.s id
  rw [returnInputStep_moved q t row carried id hmove]
  obtain ⟨ow, L, m, hL, -⟩ := leftFrom_eq q (q.s.tasks.getD (taskIndex q.s.tasks id).1 default)
    (lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default))
  simp only [hL]
  refine ReturnStep.of_left (ow := ow) (L := L) (m := m) ?_
  exact returnStep_shape (q := { q with s := { q.s with owed := ow, lastEffect := L }, effects := q.effects ++ m })
    hfound (returnedInput q.s id) carried (returnWhy q.s t row id) hid hat hl

private theorem forIn_yield_invariant {α β : Type} (l : List α) (init : β) (g : α → β → β) (P : β → Prop)
    (h0 : P init) (hs : ∀ a ∈ l, ∀ b, P b → P (g a b)) :
    P (Id.run (forIn l init fun a b => pure (ForInStep.yield (g a b)))) :=
  forIn_invariant_mem l init _ P h0 hs

/-- A task that implements nothing has no implementing place: `lastImplementation` answers 0. -/
theorem lastImplementation_of_implements {t : Task} (h : implements t = false) : lastImplementation t = 0 := by
  have hall : ∀ s ∈ t.line.reverse, s.implements = false := by
    intro s hs
    unfold implements at h
    simpa using List.any_eq_false.mp h s (List.mem_reverse.mp hs)
  unfold lastImplementation
  simp only [Id.run_bind]
  generalize t.line.reverse = l at hall ⊢
  generalize Int64.ofNat t.line.length = p
  induction l generalizing p with
  | nil => rfl
  | cons s rest ih =>
    rw [List.forIn_cons]
    simp only [hall s List.mem_cons_self, Bool.false_eq_true, ↓reduceIte]
    exact ih (fun x hx => hall x (List.mem_cons_of_mem _ hx)) (p - 1)

/-- `waitAttestation` keeps the line of the task it holds. -/
theorem waitAttestation_line (st : Stepping) (ti : Nat) (hi : ti < st.s.tasks.length) :
    ((waitAttestation st ti).s.tasks.getD ti default).line = (st.s.tasks.getD ti default).line := by
  obtain ⟨ra, hw⟩ := waitAttestation_spec st ti
  rw [hw]
  split
  · simp only [putTask, getD_set_self hi]
  · rfl

/-- The hold keeps the task at `j` if every listed input found at `j` has no implementing place. -/
private theorem holdInputs_getD (ids : List String) (st : Stepping) (j : Nat)
    (hskip : ∀ id ∈ ids, (taskIndex st.s.tasks id).1 = j →
      lastImplementation (st.s.tasks.getD j default) = 0) :
    (holdInputs st ids).s.tasks.getD j default = st.s.tasks.getD j default := by
  induction ids generalizing st with
  | nil => rfl
  | cons id ids ih =>
    unfold holdInputs
    dsimp only
    split
    · exact ih st (fun a ha => hskip a (List.mem_cons_of_mem _ ha))
    · rename_i hguard
      rcases waitVerifying_getD st (taskIndex st.s.tasks id).1 j with hkeep | ⟨hidx, -, -, -⟩
      · refine (ih (waitVerifying st (taskIndex st.s.tasks id).1) ?_).trans hkeep
        intro a ha haidx
        rw [taskIndex_of_ids a (waitVerifying_tasks st (taskIndex st.s.tasks id).1).2.1] at haidx
        rw [hkeep]
        exact hskip a (List.mem_cons_of_mem _ ha) haidx
      · exfalso
        apply hguard
        rw [← hidx, hskip id List.mem_cons_self hidx.symm]
        simp

theorem returnAttested_task_ids (st : Stepping) (ti : Nat) (c : Handoff) (hi : ti < st.s.tasks.length) :
    (returnAttested st ti c).2.s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  by_cases hf : failedFor st ti = []
  · rw [returnAttested_no_external_failure st ti c (Or.inl hf)]
  let first := afterFailureTells st ti
  let ids := failedExternalFor st ti
  let ts := (waitingAfterFailure st ti).s.tasks
  have hwids : ts.map (·.id) = st.s.tasks.map (·.id) := by
    unfold ts waitingAfterFailure
    split
    · exact (waitAttestation_shape st ti hi).2.2.2.1
    · rfl
  have hstart : ReturnShape st ts ids first := by
    unfold ts first afterFailureTells
    by_cases ho : ownFailure st ti = true
    · simp only [waitingAfterFailure, ho, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      obtain ⟨ht, hap, -, -, hmv, -, m, hm, -⟩ := returnAttested_tells st _ _
      exact ⟨hap, hmv, congrArg (List.map (·.id)) ht, fun j _ => congrArg (·.getD j default) ht, m, hm⟩
    · have hn := Bool.of_not_eq_true ho
      simp only [waitingAfterFailure, hn, Bool.not_false, ↓reduceIte]
      exact returnTells_shape st ti _ _ ids hi
  cases hv : aTaskVerifies st.s.tasks
  · rw [returnAttested_external_trace st ti c hf hv, returnInputTrace_loop]
    refine ((forIn_invariant_mem _ _ _ (ReturnShape st ts ids) hstart ?_).2.2.1).trans hwids
    intro id hm q hq
    have hfnd : id ∈ ts.map (·.id) := hwids ▸ failedExternalFor_found hf id hm
    by_cases hc : (!revocable (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) ||
        lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) == 0) = true
    · rw [returnInputStep_skipped q _ _ _ id hc]
      exact hq
    · exact returnShape_step hq hm hfnd (returnInputStep_returnStep (hq.2.2.1 ▸ hfnd) _ _ _ (Bool.of_not_eq_true hc))
  · rw [returnAttested_of_failed st ti c hf]
    simp only [hv, ↓reduceIte]
    have hmap : (holdInputs first ids).s.tasks.map (·.id) = first.s.tasks.map (·.id) := by
      simpa only [List.map_map, Function.comp_def, idStatePlace] using
        congrArg (List.map (fun p : String × TaskState × Int64 => p.1)) (holdInputs_frame first ids).1
    exact hmap.trans (hstart.2.2.1.trans hwids)

/-- A false result leaves the failing task at its row, but may return or hold other tasks. -/
theorem returnAttested_false_row {st : Stepping} {ti : Nat} {c : Handoff}
    (h : (returnAttested st ti c).1 = false) :
    (returnAttested st ti c).2.s.tasks.getD ti default = st.s.tasks.getD ti default := by
  by_cases hf : failedFor st ti = []
  · rw [returnAttested_no_external_failure st ti c (Or.inl hf)]
  have ho : ownFailure st ti = true := by
    rw [returnAttested_of_failed st ti c hf] at h
    change (!ownFailure st ti) = false at h
    cases ho : ownFailure st ti <;> simp [ho] at h ⊢
  let first := afterFailureTells st ti
  let ids := failedExternalFor st ti
  have hfirst : ReturnShape st st.s.tasks ids first := by
    unfold first afterFailureTells
    simp only [waitingAfterFailure, ho, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    obtain ⟨ht, hap, -, -, hmv, -, m, hm, -⟩ := returnAttested_tells st _ _
    exact ⟨hap, hmv, congrArg (List.map (·.id)) ht, fun j _ => congrArg (·.getD j default) ht, m, hm⟩
  have hskip : ∀ id ∈ ids, (st.s.tasks.getD ti default).id ≠ id :=
    fun id hi => (failedExternalFor_ne_own st ti id hi).symm
  have hrow := hfirst.2.2.2.1 ti hskip
  by_cases hv : aTaskVerifies st.s.tasks = true
  · rw [returnAttested_of_failed st ti c hf]
    simp only [hv, ↓reduceIte]
    refine (holdInputs_getD ids first ti ?_).trans hrow
    intro id hm hidx
    exfalso
    apply hskip id hm
    rw [← hidx, ← getD_id_of_ids hfirst.2.2.1]
    exact (taskIndex_found (hfirst.2.2.1 ▸ failedExternalFor_found hf id hm)).2.2
  · rw [returnAttested_external_trace st ti c hf (Bool.of_not_eq_true hv), returnInputTrace_loop]
    refine (forIn_invariant_mem _ _ _ (ReturnShape st st.s.tasks ids) hfirst ?_).2.2.2.1 ti hskip
    intro id hm q hq
    have hfound := failedExternalFor_found hf id hm
    by_cases hc : (!revocable (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) ||
        lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) == 0) = true
    · rw [returnInputStep_skipped q _ _ _ id hc]
      exact hq
    · exact returnShape_step hq hm hfound
        (returnInputStep_returnStep (hq.2.2.1 ▸ hfound) _ _ _ (Bool.of_not_eq_true hc))

theorem returnAttested_returns (st : Stepping) (ti : Nat) (c : Handoff)
    (hi : ti < st.s.tasks.length) (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
      (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry ≠ [])
    :
    let p := returnAttested st ti c
    p.1 = true ∧ p.2.s.applied = st.s.applied ∧ p.2.s.movedAt = st.s.movedAt ∧
    p.2.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    (p.2.s.tasks.getD ti default).wait = WaitAttestation ∧
    (p.2.s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» ∧
    (∀ j, j ≠ ti → (∀ id ∈ failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
        (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry,
        (st.s.tasks.getD j default).id ≠ id) →
      p.2.s.tasks.getD j default = st.s.tasks.getD j default) ∧
    ∃ m, p.2.effects = st.effects ++ m := by
  have hfound := failedInputs_found (s := st.s) (place := (st.s.tasks.getD ti default).«at»)
    (entry := (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry) himp
  obtain ⟨-, -, -, wids, -, -, -⟩ := waitAttestation_shape st ti hi
  have hwline := waitAttestation_line st ti hi
  have htells : (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)).s.tasks =
      (waitAttestation st ti).s.tasks :=
    (returnAttested_tells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)).1
  have key : ∀ q, ReturnShape st (waitAttestation st ti).s.tasks
      (failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
        (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry) q ∧
      q.s.tasks.getD ti default = (waitAttestation st ti).s.tasks.getD ti default →
      q.s.applied = st.s.applied ∧ q.s.movedAt = st.s.movedAt ∧
      q.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
      (q.s.tasks.getD ti default).wait = WaitAttestation ∧
      (q.s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» ∧
      (∀ j, j ≠ ti → (∀ id ∈ failedInputs st.s (st.s.tasks.getD ti default)
        (st.s.tasks.getD ti default).«at»
        (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry,
        (st.s.tasks.getD j default).id ≠ id) → q.s.tasks.getD j default = st.s.tasks.getD j default) ∧
      ∃ m, q.effects = st.effects ++ m :=
    fun _ h => returns_of_shape hi h.2 h.1
  have hfst := returnAttested_nonimplementing st ti c himp hf
  refine ⟨hfst, ?_⟩
  by_cases hv : aTaskVerifies st.s.tasks = true
  · rw [returnAttested_held_trace st ti c ha himp hin hf hv]
    let first := failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)
    have hstart : ReturnShape st (waitAttestation st ti).s.tasks (failedFor st ti) first :=
      returnTells_shape st ti _ _ _ hi
    obtain ⟨hap, hmoved, hids, hother, heffects⟩ := hstart
    obtain ⟨hframe, hap', hmoved', heffects'⟩ := holdInputs_frame first (failedFor st ti)
    have hids' : (holdInputs first (failedFor st ti)).s.tasks.map (·.id) = first.s.tasks.map (·.id) := by
      simpa only [List.map_map, Function.comp_def, idStatePlace] using
        congrArg (List.map (fun p : String × TaskState × Int64 => p.1)) hframe
    have hfound' : ∀ id ∈ failedFor st ti, id ∈ first.s.tasks.map (·.id) := by
      rw [hids, wids]
      exact hfound
    refine key _ ⟨⟨hap'.trans hap, hmoved'.trans hmoved, hids'.trans hids, ?_, ?_⟩, ?_⟩
    · intro j hj
      refine (holdInputs_getD (failedFor st ti) first j ?_).trans (hother j hj)
      intro id hid hidx
      exfalso
      apply hj id hid
      rw [← hidx, ← getD_id_of_ids hids]
      exact (taskIndex_found (hfound' id hid)).2.2
    · rw [heffects']
      exact heffects
    · have htask : first.s.tasks.getD ti default = (waitAttestation st ti).s.tasks.getD ti default :=
        congrArg (·.getD ti default) htells
      refine (holdInputs_getD (failedFor st ti) first ti ?_).trans htask
      intro _ _ _
      rw [htask, lastImplementation_line hwline, lastImplementation_of_implements himp]
  have hv := Bool.of_not_eq_true hv
  rw [returnAttested_input_trace st ti c ha himp hin hf hv, returnInputTrace_loop]
  refine key _ (forIn_yield_invariant _ _ _
    (fun q => ReturnShape st (waitAttestation st ti).s.tasks
      (failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
        (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry) q ∧
      q.s.tasks.getD ti default = (waitAttestation st ti).s.tasks.getD ti default)
    ⟨returnTells_shape st ti _ _ _ hi, congrArg (·.getD ti default) htells⟩ ?_)
  intro id hid q hq
  have hfW : id ∈ (waitAttestation st ti).s.tasks.map (·.id) := wids ▸ hfound id hid
  have hfq : id ∈ q.s.tasks.map (·.id) := hq.1.2.2.1 ▸ hfW
  by_cases hc : ((!revocable (q.s.tasks.getD (taskIndex q.s.tasks id).1 default)) ||
      lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) == 0) = true
  · rw [returnInputStep_skipped q _ _ _ id hc]
    exact hq
  · have hne : (taskIndex q.s.tasks id).1 ≠ ti := by
      intro heq
      apply hc
      rw [heq, hq.2, lastImplementation_line hwline, lastImplementation_of_implements himp]
      simp
    exact returnShape_keep hq hid hfW hne (returnInputStep_returnStep hfq _ _ _ (Bool.of_not_eq_true hc))

/-! ## Where each failed input goes -/

/-- `forIn_invariant_mem` for a loop whose every pass goes on, where the invariant may read the
elements already passed. -/
theorem forIn_yield_mem {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : List α → β → Prop) (h0 : P [] init)
    (hs : ∀ done a b, a ∈ l → P done b → ∃ b', f a b = ForInStep.yield b' ∧ P (done ++ [a]) b') :
    P l (forIn l init f) := by
  suffices ∀ (l' done : List α) (b : β), (∀ a ∈ l', a ∈ l) → P done b → P (done ++ l') (forIn l' b f) by
    simpa using this l [] init (fun _ h => h) h0
  intro l'
  induction l' with
  | nil => intro done b _ h; simp only [List.append_nil]; exact h
  | cons a l' ih =>
    intro done b hl h
    obtain ⟨b', hf, hP⟩ := hs done a b (hl a List.mem_cons_self) h
    rw [List.forIn_cons, hf]
    have := ih (done ++ [a]) b' (fun x hx => hl x (List.mem_cons_of_mem _ hx)) hP
    rw [List.append_assoc, List.singleton_append] at this
    exact this

/-- `ReturnShape`, and where the task of the failed input `id0` stands: as it started, `T0`, until
the loop passes `id0`, and from then on at `T0`'s last implementing place on `T0`'s line. -/
def PlaceShape (st : Stepping) (ts : List Task) (L : List String) (id0 : String) (T0 : Task)
    (done : List String) (q : Stepping) : Prop :=
  ReturnShape st ts L q ∧
    (id0 ∈ done → (q.s.tasks.getD (taskIndex ts id0).1 default).«at» = lastImplementation T0 ∧
      (q.s.tasks.getD (taskIndex ts id0).1 default).line = T0.line) ∧
    (id0 ∉ done → q.s.tasks.getD (taskIndex ts id0).1 default = T0)

theorem placeShape_skip {st q : Stepping} {ts : List Task} {L done : List String} {id0 a : String} {T0 : Task}
    (hq : PlaceShape st ts L id0 T0 done q) (hT0 : revocable T0 = true) (hT0' : lastImplementation T0 ≠ 0)
    (hc : (!revocable (q.s.tasks.getD (taskIndex q.s.tasks a).1 default) ||
      lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks a).1 default) == 0) = true) :
    PlaceShape st ts L id0 T0 (done ++ [a]) q := by
  obtain ⟨hRS, hin, hout⟩ := hq
  refine ⟨hRS, fun hm => ?_, fun hn => hout fun h => hn (List.mem_append_left _ h)⟩
  rcases List.mem_append.mp hm with h | h
  · exact hin h
  · simp only [List.mem_singleton] at h
    subst h
    by_cases hd : id0 ∈ done
    · exact hin hd
    · rw [taskIndex_of_ids id0 hRS.2.2.1, hout hd, hT0] at hc
      simp [hT0'] at hc

theorem placeShape_step {st q r : Stepping} {ts : List Task} {L done : List String} {id0 a : String} {T0 : Task}
    (hq : PlaceShape st ts L id0 T0 done q) (hL : a ∈ L) (hf : a ∈ ts.map (·.id)) (hf0 : id0 ∈ ts.map (·.id))
    (hr : ReturnStep q r (taskIndex q.s.tasks a).1 a) : PlaceShape st ts L id0 T0 (done ++ [a]) r := by
  obtain ⟨hRS, hin, hout⟩ := hq
  have qids := hRS.2.2.1
  have hRS' := returnShape_step hRS hL hf hr
  obtain ⟨-, -, -, w, rt, -, wat, wl⟩ := hr
  have hidx : taskIndex q.s.tasks a = taskIndex ts a := taskIndex_of_ids a qids
  obtain ⟨-, hka, hkaid⟩ := taskIndex_found hf
  obtain ⟨-, -, hk0id⟩ := taskIndex_found hf0
  refine ⟨hRS', ?_, ?_⟩
  · intro hm
    by_cases ha0 : a = id0
    · subst ha0
      have hlen : (taskIndex ts a).1 < q.s.tasks.length := by
        rw [← List.length_map (f := (·.id)), qids, List.length_map]
        exact hka
      have hline : (q.s.tasks.getD (taskIndex ts a).1 default).line = T0.line := by
        by_cases hd : a ∈ done
        · exact (hin hd).2
        · rw [hout hd]
      rw [hidx] at rt wat wl
      rw [rt, getD_set_self hlen]
      exact ⟨wat.trans (lastImplementation_line hline), wl.trans hline⟩
    · have hne : (taskIndex q.s.tasks a).1 ≠ (taskIndex ts id0).1 := by
        rw [hidx]
        intro h
        apply ha0
        rw [← hkaid, h, hk0id]
      rw [rt, getD_set_ne hne]
      apply hin
      rcases List.mem_append.mp hm with h | h
      · exact h
      · simp only [List.mem_singleton] at h
        exact absurd h.symm ha0
  · intro hn
    have ha0 : a ≠ id0 := fun h => hn (List.mem_append_right _ (List.mem_singleton.mpr h.symm))
    have hne : (taskIndex q.s.tasks a).1 ≠ (taskIndex ts id0).1 := by
      rw [hidx]
      intro h
      apply ha0
      rw [← hkaid, h, hk0id]
    rw [rt, getD_set_ne hne]
    exact hout fun h => hn (List.mem_append_left _ h)

/-- Each failed input that is revocable and has an implementing step goes back to its last implementing place,
wherever some input failed. -/
theorem returnAttested_places (st : Stepping) (ti : Nat) (c : Handoff)
    (hi : ti < st.s.tasks.length) (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
      (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry ≠ [])
    (hv : aTaskVerifies st.s.tasks = false)
    :
    ∀ id ∈ failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
      (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry,
      revocable (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) = true →
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ≠ 0 →
      ((returnAttested st ti c).2.s.tasks.getD (taskIndex st.s.tasks id).1 default).«at» =
        lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) := by
  intro id0 hid0 hgoes hlast
  have hfound := failedInputs_found (s := st.s) (place := (st.s.tasks.getD ti default).«at»)
    (entry := (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry) himp
  obtain ⟨-, -, -, wids, -, -, wj⟩ := waitAttestation_shape st ti hi
  have hf0W : id0 ∈ (waitAttestation st ti).s.tasks.map (·.id) := wids ▸ hfound id0 hid0
  have hidx0 : taskIndex (waitAttestation st ti).s.tasks id0 = taskIndex st.s.tasks id0 := taskIndex_of_ids id0 wids
  have hkti : (taskIndex st.s.tasks id0).1 ≠ ti := by
    intro h
    apply hlast
    rw [h, lastImplementation_of_implements himp]
  have key : ∀ q, PlaceShape st (waitAttestation st ti).s.tasks
      (failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
        (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry)
      id0 (st.s.tasks.getD (taskIndex st.s.tasks id0).1 default)
      (failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
        (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry) q →
      (q.s.tasks.getD (taskIndex st.s.tasks id0).1 default).«at» =
        lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id0).1 default) := by
    intro q hq
    have := (hq.2.1 hid0).1
    rwa [hidx0] at this
  rw [returnAttested_input_trace st ti c ha himp hin hf hv, returnInputTrace_loop]
  refine key _ (forIn_yield_mem _ _ _ _ ⟨returnTells_shape st ti _ _ _ hi, fun h => absurd h List.not_mem_nil,
    fun _ => ?_⟩ ?_)
  · rw [hidx0]
    exact (congrArg (fun l => l.getD (taskIndex st.s.tasks id0).1 default)
      (returnAttested_tells (waitAttestation st ti) _ _).1).trans (wj _ hkti)
  intro done id q hid hq
  have hfW : id ∈ (waitAttestation st ti).s.tasks.map (·.id) := wids ▸ hfound id hid
  have hfq : id ∈ q.s.tasks.map (·.id) := hq.1.2.2.1 ▸ hfW
  by_cases hc : ((!revocable (q.s.tasks.getD (taskIndex q.s.tasks id).1 default)) ||
      lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) == 0) = true
  · rw [returnInputStep_skipped q _ _ _ id hc]
    exact ⟨q, rfl, placeShape_skip hq hgoes hlast hc⟩
  · exact ⟨_, rfl, placeShape_step hq hid hfW hf0W
      (returnInputStep_returnStep hfq _ _ _ (Bool.of_not_eq_true hc))⟩

/-! ## Effects emitted by a return -/

def failedTellSegments (st : Stepping) (t : Task) : List String → List (String × List Effect)
  | [] => []
  | id :: ids =>
    let next := tellInputHead st id (evidenceOf st.s.evidence id t.id t.«at»).1.sourceHead "failed"
      (evidenceOf st.s.evidence id t.id t.«at»).1.readHead
    (id, next.effects.drop st.effects.length) :: failedTellSegments next t ids

theorem failedTellSegments_inputs (st : Stepping) (t : Task) (ids : List String) :
    (failedTellSegments st t ids).map Prod.fst = ids := by
  induction ids generalizing st with
  | nil => rfl
  | cons id ids ih => simp [failedTellSegments, ih]

theorem failedTells_cons (st : Stepping) (t : Task) (id : String) (ids : List String) :
    failedTells st t (id :: ids) =
      failedTells (tellInputHead st id (evidenceOf st.s.evidence id t.id t.«at»).1.sourceHead "failed"
        (evidenceOf st.s.evidence id t.id t.«at»).1.readHead) t ids := by
  simp [failedTells, List.forIn_cons]

theorem failedTellSegments_effects (st : Stepping) (t : Task) (ids : List String) :
    (failedTells st t ids).effects =
      st.effects ++ (failedTellSegments st t ids).flatMap Prod.snd := by
  induction ids generalizing st with
  | nil => simp [failedTells, failedTellSegments]
  | cons id ids ih =>
    let next := tellInputHead st id (evidenceOf st.s.evidence id t.id t.«at»).1.sourceHead "failed"
      (evidenceOf st.s.evidence id t.id t.«at»).1.readHead
    obtain ⟨_, _, _, _, _, _, m, hm, _⟩ :=
      tellInputHead_shape st id (evidenceOf st.s.evidence id t.id t.«at»).1.sourceHead "failed"
        (evidenceOf st.s.evidence id t.id t.«at»).1.readHead
    have hn : next.effects = st.effects ++ m := hm
    have hd : next.effects.drop st.effects.length = m := by simp [hn]
    rw [failedTells_cons]
    change (failedTells next t ids).effects = _
    rw [ih next]
    simp only [failedTellSegments, List.flatMap_cons, List.flatMap_nil]
    change next.effects ++ _ = st.effects ++ (next.effects.drop st.effects.length ++ _)
    rw [hd, hn, List.append_assoc]

/-- What `waitAttestation` keeps of the state, and the effects it adds: the moots of the starts it withdraws. -/
theorem waitAttestation_fields (st : Stepping) (ti : Nat) :
    (waitAttestation st ti).s.issue = st.s.issue ∧ (waitAttestation st ti).s.evidence = st.s.evidence ∧
    ∃ moots, (waitAttestation st ti).effects = st.effects ++ moots ∧ ∀ f ∈ moots, f.kind = EffectMoot := by
  obtain ⟨ra, hw⟩ := waitAttestation_spec st ti
  rw [hw]
  split
  · exact ⟨rfl, rfl, _, rfl, fun f hf => (mem_emitted_moot hf).1⟩
  · exact ⟨rfl, rfl, [], by simp, by simp⟩

/-- The effects a failed attestation's return adds, in order: the moots of the attester's starts its wait withdraws,
the tells of the failed heads of the inputs not on main (`toldFor`), then the rest: no tell names an input whose work
is on main (main's `returnable`, `workflow/attestation.go:427-436` at cybermonklabs/legion#9982's 22fa0ba1). -/
theorem input_tells_prefix (st : Stepping) (ti : Nat) (c : Handoff)
    (hi : ti < st.s.tasks.length) (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedFor st ti ≠ []) :
    ∃ moots inputTells rest,
      (returnAttested st ti c).2.effects = st.effects ++ moots ++ inputTells ++ rest ∧
      (∀ f ∈ moots, f.kind = EffectMoot) ∧
      inputTells = (failedTellSegments (waitAttestation st ti) (st.s.tasks.getD ti default)
        (toldFor st ti)).flatMap Prod.snd ∧
      ∀ f ∈ inputTells, f.kind = EffectTell ∧ ∃ id ∈ toldFor st ti,
        f.tell.why = inputHeadWords id st.s.issue "failed"
          (evidenceOf st.s.evidence id (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»).1.readHead
          (evidenceOf st.s.evidence id (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»).1.sourceHead
          f.tell.task := by
  obtain ⟨hiw, hew, moots, heff, hmoots⟩ := waitAttestation_fields st ti
  obtain ⟨_, _, _, _, _, _, tells, htells, htells_kind⟩ :=
    returnAttested_tells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)
  have hseg : tells = (failedTellSegments (waitAttestation st ti) (st.s.tasks.getD ti default)
      (toldFor st ti)).flatMap Prod.snd := by
    exact List.append_cancel_left (htells.symm.trans (failedTellSegments_effects _ _ _))
  have hfirst : ∀ f ∈ tells, f.kind = EffectTell ∧ ∃ id ∈ toldFor st ti,
        f.tell.why = inputHeadWords id st.s.issue "failed"
          (evidenceOf st.s.evidence id (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»).1.readHead
          (evidenceOf st.s.evidence id (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»).1.sourceHead
          f.tell.task := by
    intro f hm
    simpa only [hiw, hew] using htells_kind f hm
  by_cases hv : aTaskVerifies st.s.tasks = true
  · refine ⟨moots, tells, [], ?_, hmoots, hseg, hfirst⟩
    rw [returnAttested_held_trace st ti c ha himp hin hf hv, (holdInputs_frame _ _).2.2.2, List.append_nil]
    rw [failedTells, htells, heff]
  have hv := Bool.of_not_eq_true hv
  have hfound := failedInputs_found (s := st.s) (place := (st.s.tasks.getD ti default).«at»)
    (entry := (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry) himp
  obtain ⟨_, _, _, wids, _, _, _⟩ := waitAttestation_shape st ti hi
  have htids := (returnAttested_tells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)).1
  have hstartids : (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default)
      (toldFor st ti)).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
    rw [failedTells, htids, wids]
  have key : ∀ q, ReturnShape (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti))
        (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)).s.tasks (failedFor st ti) q →
      ∃ moots' inputTells rest, q.effects = st.effects ++ moots' ++ inputTells ++ rest ∧
        (∀ f ∈ moots', f.kind = EffectMoot) ∧
        inputTells = (failedTellSegments (waitAttestation st ti) (st.s.tasks.getD ti default)
          (toldFor st ti)).flatMap Prod.snd ∧
        ∀ f ∈ inputTells, f.kind = EffectTell ∧ ∃ id ∈ toldFor st ti,
          f.tell.why = inputHeadWords id st.s.issue "failed"
            (evidenceOf st.s.evidence id (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»).1.readHead
            (evidenceOf st.s.evidence id (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»).1.sourceHead
            f.tell.task := by
    intro q hq
    obtain ⟨rest, hr⟩ := hq.2.2.2.2
    refine ⟨moots, tells, rest, ?_, hmoots, hseg, hfirst⟩
    rw [hr]
    change (failedTells _ _ _).effects ++ rest = _
    rw [failedTells, htells, heff]
  rw [returnAttested_input_trace st ti c ha himp hin hf hv, returnInputTrace_loop]
  refine key _ (forIn_yield_invariant _ _ _ _ ⟨rfl, rfl, rfl, fun _ _ => rfl, [], (List.append_nil _).symm⟩ ?_)
  intro id hid q hq
  have hfstart : id ∈ (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default)
      (toldFor st ti)).s.tasks.map (·.id) := hstartids ▸ hfound id hid
  have hfq : id ∈ q.s.tasks.map (·.id) := hq.2.2.1 ▸ hfstart
  by_cases hc : ((!revocable (q.s.tasks.getD (taskIndex q.s.tasks id).1 default)) ||
      lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) == 0) = true
  · rw [returnInputStep_skipped q _ _ _ id hc]
    exact hq
  · exact returnShape_step hq hid hfstart (returnInputStep_returnStep hfq _ _ _ (Bool.of_not_eq_true hc))

theorem oweFailedFrom_shape (effects : List Effect) (from_ : Nat) (id : String) (why : FailedInput) :
    oweFailedFrom effects from_ id why = effects ∨
      ∃ i, from_ ≤ i ∧ oweFailedFrom effects from_ id why =
        effects.set i { effects.getD i default with owe.failed := why } := by
  unfold oweFailedFrom
  simp only [Id.run_bind]
  have key : ∀ p : Option Nat × Nat, (p.1 = none ∨ ∃ i, p.1 = some i ∧ from_ ≤ i) →
      ((Id.run (forIn effects p fun e __s =>
          if (decide (__s.2 ≥ from_) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id) = true then
            pure (ForInStep.yield (some __s.2, __s.2 + 1))
          else pure (ForInStep.yield (__s.1, __s.2 + 1))) : Option Nat × Nat).1 = none ∨
        ∃ i, (Id.run (forIn effects p fun e __s =>
          if (decide (__s.2 ≥ from_) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id) = true then
            pure (ForInStep.yield (some __s.2, __s.2 + 1))
          else pure (ForInStep.yield (__s.1, __s.2 + 1))) : Option Nat × Nat).1 = some i ∧ from_ ≤ i) := by
    intro p hp
    refine forIn_invariant effects p _ (fun q => q.1 = none ∨ ∃ i, q.1 = some i ∧ from_ ≤ i) hp ?_
    intro e q hq
    split
    · rename_i hc
      simp only [Bool.and_eq_true, decide_eq_true_eq] at hc
      exact Or.inr ⟨q.2, rfl, hc.1.1⟩
    · exact hq
  have hk := key (none, 0) (Or.inl rfl)
  split
  · exact Or.inl rfl
  · rename_i at_ heq
    rcases hk with h | ⟨i, hi, hge⟩
    · rw [heq] at h
      cases h
    · rw [heq] at hi
      cases hi
      exact Or.inr ⟨at_, hge, rfl⟩

theorem oweFailedFrom_account (effects : List Effect) (from_ : Nat) (id : String) (why : FailedInput) :
    oweFailedFrom effects from_ id why = effects ∨
      ∃ i, from_ ≤ i ∧
        (∀ j, j ≠ i →
          (oweFailedFrom effects from_ id why).getD j default = effects.getD j default) ∧
        (i < effects.length →
          (oweFailedFrom effects from_ id why).getD i default =
            { effects.getD i default with owe.failed := why }) := by
  rcases oweFailedFrom_shape effects from_ id why with h | ⟨i, hi, h⟩
  · exact Or.inl h
  · refine Or.inr ⟨i, hi, ?_, ?_⟩
    · intro j hj
      rw [h]
      exact getD_set_ne (Ne.symm hj)
    · intro hlt
      rw [h, getD_set_self hlt]

def returnedOwe (id : String) : Effect :=
  { (default : Effect) with kind := EffectOweTask, owe := { (default : Owe) with task := id } }

/-- The effect at `i`, at or after `from_`, owes `id`'s start: an `owe_task`, or an `await_agent` that keeps it
until its agent is free. -/
def OweAt (effects : List Effect) (from_ : Nat) (id : String) (i : Nat) : Prop :=
  from_ ≤ i ∧ ∃ e, effects[i]? = some e ∧ (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) ∧ e.owe.task = id

/-- Only the last start of `id` owed at or after `from_` receives the failure; if there is none,
the effects are unchanged. -/
def FailureMark (before after : List Effect) (from_ : Nat) (id : String) (why : FailedInput) : Prop :=
  ((∀ i, ¬ OweAt before from_ id i) → after = before) ∧
  (∀ i e, from_ ≤ i → before[i]? = some e → (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) →
    e.owe.task = id →
    (∀ j, i < j → ¬ OweAt before from_ id j) →
    after = before.set i { e with owe.failed := why })

def LastReturnedOwe (f : List Effect → Nat → String → FailedInput → List Effect) : Prop :=
  ∀ effects from_ id why, FailureMark effects (f effects from_ id why) from_ id why

theorem OweAt.lt {effects : List Effect} {from_ : Nat} {id : String} {i : Nat}
    (h : OweAt effects from_ id i) : i < effects.length := by
  obtain ⟨_, e, he, _⟩ := h
  exact (List.getElem?_eq_some_iff.mp he).1

theorem oweAt_append_lt {done : List Effect} {e : Effect} {from_ : Nat} {id : String} {i : Nat}
    (hi : i < done.length) : OweAt (done ++ [e]) from_ id i ↔ OweAt done from_ id i := by
  unfold OweAt
  rw [List.getElem?_append_left hi]

theorem oweAt_append_self {done : List Effect} {e : Effect} {from_ : Nat} {id : String} :
    OweAt (done ++ [e]) from_ id done.length ↔
      from_ ≤ done.length ∧ (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) ∧ e.owe.task = id := by
  constructor
  · rintro ⟨hf, e', he, hk, ht⟩
    rw [List.getElem?_concat_length, Option.some.injEq] at he
    subst he
    exact ⟨hf, hk, ht⟩
  · rintro ⟨hf, hk, ht⟩
    exact ⟨hf, e, List.getElem?_concat_length, hk, ht⟩

theorem oweAt_append_cases {done : List Effect} {e : Effect} {from_ : Nat} {id : String} {i : Nat}
    (h : OweAt (done ++ [e]) from_ id i) :
    (i < done.length ∧ OweAt done from_ id i) ∨
      (i = done.length ∧ from_ ≤ done.length ∧ (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) ∧
        e.owe.task = id) := by
  have hlt := h.lt
  simp only [List.length_append, List.length_singleton] at hlt
  by_cases hi : i < done.length
  · exact Or.inl ⟨hi, (oweAt_append_lt hi).mp h⟩
  · have he : i = done.length := by omega
    subst he
    exact Or.inr ⟨rfl, oweAt_append_self.mp h⟩

/-- What the loop of `oweFailedFrom` holds after the effects `done`: its index counts them, and what it
found is the last start of `id` owed at or after `from_` among them, if there is one. -/
def OweSearch (done : List Effect) (from_ : Nat) (id : String) (q : Option Nat × Nat) : Prop :=
  q.2 = done.length ∧ (q.1 = none → ∀ i, ¬ OweAt done from_ id i) ∧
    ∀ a, q.1 = some a → OweAt done from_ id a ∧ ∀ j, a < j → ¬ OweAt done from_ id j

theorem oweSearch_hit {done : List Effect} {e : Effect} {from_ : Nat} {id : String} {q : Option Nat × Nat}
    (hq : OweSearch done from_ id q)
    (hc : (decide (q.2 ≥ from_) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id) =
      true) :
    OweSearch (done ++ [e]) from_ id (some q.2, q.2 + 1) := by
  obtain ⟨hlen, -, -⟩ := hq
  simp only [Bool.and_eq_true, Bool.or_eq_true, decide_eq_true_eq, beq_iff_eq] at hc
  obtain ⟨⟨hge, hk⟩, ht⟩ := hc
  refine ⟨by simp [hlen], fun h => absurd h (by simp), fun a ha => ?_⟩
  have ha' : q.2 = a := by simpa using ha
  subst ha'
  refine ⟨?_, fun j hj hoj => ?_⟩
  · rw [hlen]
    exact oweAt_append_self.mpr ⟨by omega, hk, ht⟩
  · have hlt := hoj.lt
    simp only [List.length_append, List.length_singleton] at hlt
    omega

theorem oweSearch_miss {done : List Effect} {e : Effect} {from_ : Nat} {id : String} {q : Option Nat × Nat}
    (hq : OweSearch done from_ id q)
    (hc : ¬ (decide (q.2 ≥ from_) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id) =
      true) :
    OweSearch (done ++ [e]) from_ id (q.1, q.2 + 1) := by
  obtain ⟨hlen, hnone, hsome⟩ := hq
  have hnew : ¬ OweAt (done ++ [e]) from_ id done.length := by
    intro h
    obtain ⟨hf, hk, ht⟩ := oweAt_append_self.mp h
    apply hc
    simp only [Bool.and_eq_true, Bool.or_eq_true, decide_eq_true_eq, beq_iff_eq]
    exact ⟨⟨by omega, hk⟩, ht⟩
  refine ⟨by simp [hlen], fun h i hi => ?_, fun a ha => ?_⟩
  · rcases oweAt_append_cases hi with ⟨_, hi'⟩ | ⟨rfl, -⟩
    · exact hnone h i hi'
    · exact hnew hi
  · obtain ⟨hoa, hafter⟩ := hsome a ha
    refine ⟨(oweAt_append_lt hoa.lt).mpr hoa, fun j hj hoj => ?_⟩
    rcases oweAt_append_cases hoj with ⟨_, hj'⟩ | ⟨rfl, -⟩
    · exact hafter j hj hj'
    · exact hnew hoj

theorem oweFailedFrom_search (effects : List Effect) (from_ : Nat) (id : String) :
    OweSearch effects from_ id (Id.run (forIn effects ((none : Option Nat), 0) fun e __s =>
      if (decide (__s.2 ≥ from_) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id) =
          true then
        pure (ForInStep.yield (some __s.2, __s.2 + 1))
      else pure (ForInStep.yield (__s.1, __s.2 + 1))) : Option Nat × Nat) := by
  refine forIn_yield_induct effects _ _ (fun done q => OweSearch done from_ id q)
    ⟨rfl, fun _ i h => absurd h.lt (by simp), fun a h => absurd h (by simp)⟩ ?_
  intro done e q hq
  split
  · rename_i hc
    exact ⟨_, rfl, oweSearch_hit hq hc⟩
  · rename_i hc
    exact ⟨_, rfl, oweSearch_miss hq hc⟩

theorem oweFailedFrom_none (effects : List Effect) (from_ : Nat) (id : String) (why : FailedInput)
    (hno : ∀ i, ¬ OweAt effects from_ id i) : oweFailedFrom effects from_ id why = effects := by
  obtain ⟨-, -, hsome⟩ := oweFailedFrom_search effects from_ id
  unfold oweFailedFrom
  simp only [Id.run_bind]
  split
  · rfl
  · rename_i a heq
    exact absurd (hsome a heq).1 (hno a)

theorem oweFailedFrom_last (effects : List Effect) (from_ : Nat) (id : String) (why : FailedInput) {i : Nat}
    (hi : OweAt effects from_ id i) (hlast : ∀ j, i < j → ¬ OweAt effects from_ id j) :
    oweFailedFrom effects from_ id why = effects.set i { effects.getD i default with owe.failed := why } := by
  obtain ⟨-, hnone, hsome⟩ := oweFailedFrom_search effects from_ id
  unfold oweFailedFrom
  simp only [Id.run_bind]
  split
  · rename_i heq
    exact absurd hi (hnone heq i)
  · rename_i a heq
    obtain ⟨ha, hafter⟩ := hsome a heq
    have hai : a = i := by
      rcases Nat.lt_trichotomy a i with hlt | heq' | hgt
      · exact absurd hi (hafter i hlt)
      · exact heq'
      · exact absurd ha (hlast a hgt)
    subst hai
    rfl

theorem oweFailedFrom_last_returned_owe : LastReturnedOwe oweFailedFrom := by
  intro effects from_ id why
  refine ⟨oweFailedFrom_none effects from_ id why, fun i e hf he hk ht hlast => ?_⟩
  rw [oweFailedFrom_last effects from_ id why ⟨hf, e, he, hk, ht⟩ hlast]
  have hd : effects.getD i default = e := by
    simp [List.getD_eq_getElem?_getD, he]
  rw [hd]

theorem emits_effects (l : List Effect) (X : Stepping) :
    ∃ tells, (Id.run (forIn l X fun e q => pure (ForInStep.yield (emit q e).2)) : Stepping).effects =
      X.effects ++ tells ∧ tells.map Effect.kind = l.map Effect.kind := by
  refine forIn_yield_induct l X _ (fun done q => ∃ tells, q.effects = X.effects ++ tells ∧
    tells.map Effect.kind = done.map Effect.kind) ⟨[], by simp, rfl⟩ ?_
  rintro done e q ⟨tells, h1, h2⟩
  refine ⟨(emit q e).2, rfl, tells ++ [{ e with id := q.s.lastEffect + 1 }], ?_, ?_⟩
  · simp [emit, h1]
  · simp [h2]

/-- The returned input's entry effects, with the failure details written from where they start, after the withdrawal
of the place it leaves (`leftFrom`, LEGION 2026-12-19 04:37:14Z): `q` is the stepping that withdrawal leaves. The
failure marking independently specifies the last matching owe, or leaves the effects unchanged. -/
theorem returnInputStep_effects (p : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String)
    (hmove : (!revocable (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ||
      lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) == 0) = false) :
    let q := leftFrom p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
      (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default))
    ∃ entered marked,
      (enter { q with s.tasks := putTask q.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) }
        (returnedInput p.s id) true carried "" default).effects = q.effects ++ entered ∧
      FailureMark (q.effects ++ entered) marked q.effects.length id (returnWhy p.s t row id) ∧
      (returnInputStep p t row carried id).effects = marked := by
  intro q
  obtain ⟨-, -, entered, he⟩ := enter_append
    { q with s.tasks := putTask q.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) }
    (returnedInput p.s id) true carried "" default
  let X : Stepping :=
    { (enter { q with s.tasks := putTask q.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) }
        (returnedInput p.s id) true carried "" default) with
      effects := oweFailedFrom
        (enter { q with s.tasks := putTask q.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) }
          (returnedInput p.s id) true carried "" default).effects
        q.effects.length id (returnWhy p.s t row id) }
  obtain ⟨ws, hw⟩ := markAgentWait_eq X q.effects.length id (returnWhy p.s t row id)
  refine ⟨entered, oweFailedFrom (q.effects ++ entered) q.effects.length id (returnWhy p.s t row id),
    he, oweFailedFrom_last_returned_owe _ _ _ _, ?_⟩
  rw [returnInputStep_moved p t row carried id hmove]
  show (markAgentWait X q.effects.length id (returnWhy p.s t row id)).effects = _
  rw [hw]
  show oweFailedFrom _ _ _ _ = _
  rw [he]

theorem tellInputHead_no_waiters (st : Stepping) (input source verdict head : String)
    (h : tasksWaitingOn st.s.tasks input = []) :
    tellInputHead st input source verdict head = st := by
  simp [tellInputHead, h]

theorem tellInputHead_single_ineligible (st : Stepping) (input source verdict head id : String)
    (hw : tasksWaitingOn st.s.tasks input = [id])
    (bad : (!implements (taskOf st.s.tasks id).1 || (taskOf st.s.tasks id).1.«at» == 0 ||
      !((taskOf st.s.tasks id).1.state == TaskRunning || (taskOf st.s.tasks id).1.state == TaskPassed)) = true) :
    tellInputHead st input source verdict head = st := by
  simp only [tellInputHead, hw, List.forIn_cons, List.forIn_nil, Id.run_bind, Id.run_pure, bad, ↓reduceIte]

theorem tellInputHead_single_no_run (st : Stepping) (input source verdict head id : String)
    (hw : tasksWaitingOn st.s.tasks input = [id])
    (valid : (!implements (taskOf st.s.tasks id).1 || (taskOf st.s.tasks id).1.«at» == 0 ||
      !((taskOf st.s.tasks id).1.state == TaskRunning || (taskOf st.s.tasks id).1.state == TaskPassed)) = false)
    (hrun : (inputHeadRecipient st.s.runs (taskOf st.s.tasks id).1
      (if (taskOf st.s.tasks id).1.state == TaskPassed ||
          (taskOf st.s.tasks id).1.wait == WaitAttestation then
        lastImplementation (taskOf st.s.tasks id).1 else (taskOf st.s.tasks id).1.«at»)).2 = false) :
    tellInputHead st input source verdict head = st := by
  by_cases hp : ((taskOf st.s.tasks id).1.state == TaskPassed ||
      (taskOf st.s.tasks id).1.wait == WaitAttestation) = true
  · rw [ite_eq_left hp] at hrun
    simp only [tellInputHead, hw, List.forIn_cons, List.forIn_nil, Id.run_bind, Id.run_pure,
      valid, hp, hrun, Bool.not_false, Bool.false_eq_true, eq_self_iff_true, ↓reduceIte]
  · rw [ite_eq_right hp] at hrun
    simp only [tellInputHead, hw, List.forIn_cons, List.forIn_nil, Id.run_bind, Id.run_pure,
      valid, hp, hrun, Bool.not_false, Bool.false_eq_true, eq_self_iff_true, ↓reduceIte]

theorem tellInputHead_single_already_told (st : Stepping) (input source verdict head id : String)
    (hw : tasksWaitingOn st.s.tasks input = [id])
    (valid : (!implements (taskOf st.s.tasks id).1 || (taskOf st.s.tasks id).1.«at» == 0 ||
      !((taskOf st.s.tasks id).1.state == TaskRunning || (taskOf st.s.tasks id).1.state == TaskPassed)) = false)
    (hrun : (inputHeadRecipient st.s.runs (taskOf st.s.tasks id).1
      (if (taskOf st.s.tasks id).1.state == TaskPassed ||
          (taskOf st.s.tasks id).1.wait == WaitAttestation then
        lastImplementation (taskOf st.s.tasks id).1 else (taskOf st.s.tasks id).1.«at»)).2 = true)
    (told : st.s.told.contains {
      kind := ToldInputHead
      key := s!"{st.s.issue}:{st.s.generation}:{id}:{input}:{source}:{verdict}:{head}" } = true) :
    tellInputHead st input source verdict head = st := by
  by_cases hp : ((taskOf st.s.tasks id).1.state == TaskPassed ||
      (taskOf st.s.tasks id).1.wait == WaitAttestation) = true
  · rw [ite_eq_left hp] at hrun
    simp only [tellInputHead, hw, List.forIn_cons, List.forIn_nil, Id.run_bind, Id.run_pure,
      valid, hp, hrun, told, Bool.not_true, Bool.false_eq_true, eq_self_iff_true, ↓reduceIte]
  · rw [ite_eq_right hp] at hrun
    simp only [tellInputHead, hw, List.forIn_cons, List.forIn_nil, Id.run_bind, Id.run_pure,
      valid, hp, hrun, told, Bool.not_true, Bool.false_eq_true, eq_self_iff_true, ↓reduceIte]

theorem tellInputHead_single_eligible (st : Stepping) (input source verdict head id : String)
    (hw : tasksWaitingOn st.s.tasks input = [id])
    (valid : (!implements (taskOf st.s.tasks id).1 || (taskOf st.s.tasks id).1.«at» == 0 ||
      !((taskOf st.s.tasks id).1.state == TaskRunning || (taskOf st.s.tasks id).1.state == TaskPassed)) = false)
    (hrun : (inputHeadRecipient st.s.runs (taskOf st.s.tasks id).1
      (if (taskOf st.s.tasks id).1.state == TaskPassed ||
          (taskOf st.s.tasks id).1.wait == WaitAttestation then
        lastImplementation (taskOf st.s.tasks id).1 else (taskOf st.s.tasks id).1.«at»)).2 = true)
    (fresh : st.s.told.contains {
      kind := ToldInputHead
      key := s!"{st.s.issue}:{st.s.generation}:{id}:{input}:{source}:{verdict}:{head}" } = false) :
    let t := (taskOf st.s.tasks id).1
    let place := if t.state == TaskPassed || t.wait == WaitAttestation then lastImplementation t else t.«at»
    let recipient := (inputHeadRecipient st.s.runs t place).1
    let told : Told := {
      kind := ToldInputHead
      key := s!"{st.s.issue}:{st.s.generation}:{id}:{input}:{source}:{verdict}:{head}" }
    tellInputHead st input source verdict head =
      (emit { st with s.told := putTold st.s.told told }
        { (default : Effect) with
          kind := EffectTell
          tell := { claim := recipient.claim, role := recipient.role, task := id,
                    why := inputHeadWords input st.s.issue verdict head source id } }).2 := by
  by_cases hp : ((taskOf st.s.tasks id).1.state == TaskPassed ||
      (taskOf st.s.tasks id).1.wait == WaitAttestation) = true
  · rw [ite_eq_left hp] at hrun
    simp only [tellInputHead, hw, List.forIn_cons, List.forIn_nil, Id.run_bind, Id.run_pure,
      valid, hp, hrun, fresh, Bool.not_true, Bool.false_eq_true, eq_self_iff_true, ↓reduceIte]
  · rw [ite_eq_right hp] at hrun
    simp only [tellInputHead, hw, List.forIn_cons, List.forIn_nil, Id.run_bind, Id.run_pure,
      valid, hp, hrun, fresh, Bool.not_true, Bool.false_eq_true, eq_self_iff_true, ↓reduceIte]

/-! ## Coverage: the hypotheses hold together, and the return moves an input -/

/-- An attesting plan: `b` attests the implementation of `a`, which passed at its second step, and
`b`'s attestation of `a` failed. -/
def returnExample : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [{ (default : Task) with
                  id := "a", «at» := 2, state := TaskPassed,
                  line := [{ (default : LineStep) with role := Implementer, implements := true },
                           { (default : LineStep) with role := "tester" }] },
                { (default : Task) with
                  id := "b", «at» := 1, state := TaskRunning, needs := ["a"],
                  attestationTargets := some ["a"],
                  line := [{ (default : LineStep) with role := "auditor", attests := true }] }],
      evidence := [{ (default : Attestation) with
                     task := "a", attester := "b", position := 1, verdict := VerdictFail }] },
    effects := [], «at» := 0 }

/-- Without this instance the hypotheses of `returnAttested_returns` and `returnAttested_places`
could contradict one another, and both would hold of every return. -/
theorem returnAttested_coverage :
    1 < returnExample.s.tasks.length ∧ returnExample.s.attests = true ∧
    implements (returnExample.s.tasks.getD 1 default) = false ∧
    (returnExample.s.tasks.getD 1 default).state ≠ TaskPassed ∧
    attestedInputs returnExample.s (returnExample.s.tasks.getD 1 default)
      (returnExample.s.tasks.getD 1 default).«at» ≠ [] ∧
    failedInputs returnExample.s (returnExample.s.tasks.getD 1 default) (returnExample.s.tasks.getD 1 default).«at»
      (entryRun returnExample.s.runs (returnExample.s.tasks.getD 1 default).id
        (returnExample.s.tasks.getD 1 default).«at»
        (stepAt (returnExample.s.tasks.getD 1 default) (returnExample.s.tasks.getD 1 default).«at»).1.role).1.entry =
      ["a"] ∧
    revocable (returnExample.s.tasks.getD 0 default) = true ∧
    (returnExample.s.tasks.getD 1 default).id ≠ "a" ∧
    (taskIndex returnExample.s.tasks "a").1 = 0 ∧
    (returnExample.s.tasks.getD 0 default).state = TaskPassed ∧
    (returnExample.s.tasks.getD 0 default).«at» = 2 ∧
    lastImplementation (returnExample.s.tasks.getD 0 default) = 1 ∧
    ((returnAttested returnExample 1 default).2.s.tasks.getD 0 default).«at» = 1 := by
  decide

def tellSegmentsExample : Stepping :=
  { s := { (default : State) with
      tasks := [{ (default : Task) with
        id := "dependent", «at» := 1, state := TaskRunning, needs := ["a"]
        line := [{ (default : LineStep) with role := Implementer, implements := true }] }],
      runs := [{ (default : Run) with
        task := "dependent", place := 1, role := Implementer
        claim := "worker", entry := 1, given := true }] },
    effects := [], «at» := 0 }

theorem failedTellSegments_coverage :
    (failedTellSegments tellSegmentsExample default ["a", "unneeded"]).map
      (fun p => (p.1, p.2.length)) = [("a", 1), ("unneeded", 0)] := by
  decide +kernel

theorem returnInputTrace_coverage :
    let trace := (returnInputTrace returnExample (returnExample.s.tasks.getD 1 default)
      default default ["a", "b"]).1
    trace.map Prod.fst = ["a", "b"] ∧
    (trace.getD 0 default).2.1 = [] ∧
    (trace.getD 0 default).2.2 ≠ [] ∧
    (trace.getD 1 default).2.1 = (trace.getD 0 default).2.2 ∧
    (trace.getD 1 default).2.2 = (trace.getD 1 default).2.1 := by
  decide +kernel

def returnDuplicateExample : Stepping :=
  { returnExample with s := { returnExample.s with
      tasks := [returnExample.s.tasks.getD 0 default,
                { returnExample.s.tasks.getD 1 default with attestationTargets := some ["a", "a"] }] } }

theorem returnAttested_duplicate_coverage :
    implements (returnDuplicateExample.s.tasks.getD 1 default) = false ∧
    (returnDuplicateExample.s.tasks.getD 1 default).state ≠ TaskPassed ∧
    failedInputs returnDuplicateExample.s (returnDuplicateExample.s.tasks.getD 1 default) 1 0 = ["a"] ∧
    (taskIndex returnDuplicateExample.s.tasks "a").1 = 0 ∧
    ((returnAttested returnDuplicateExample 1 default).2.s.tasks.getD 0 default).«at» = 1 ∧
    ((returnAttested returnDuplicateExample 1 default).2.s.tasks.getD 1 default).wait = WaitAttestation := by
  decide

private def mixedFailure : Stepping :=
  let a := returnExample.s.tasks.getD 0 default
  let b := returnExample.s.tasks.getD 1 default
  { returnExample with s := { returnExample.s with
    tasks := [a, { b with «at» := 2, line := [{ (default : LineStep) with implements := true },
      { (default : LineStep) with role := "auditor", attests := true }] }],
    evidence := [{ (default : Attestation) with task := "b", attester := "b", position := 2, verdict := VerdictFail },
      { (default : Attestation) with task := "a", attester := "b", position := 2, verdict := VerdictFail }] } }

example :
    let q := returnAttested mixedFailure 1 default
    q.1 = false ∧ (q.2.s.tasks.getD 0 default).«at» = 1 ∧
    q.2.s.tasks.getD 1 default = mixedFailure.s.tasks.getD 1 default := by
  decide +kernel

example :
    let ownOnly := { mixedFailure with s.evidence := mixedFailure.s.evidence.take 1 }
    let q := returnAttested ownOnly 1 default
    q.1 = false ∧ q.2.effects = [] ∧ (q.2.s.tasks.getD 0 default).«at» = 2 ∧
      q.2.s.tasks.getD 1 default = ownOnly.s.tasks.getD 1 default := by
  decide +kernel

/-- info: 'Workflow.lastImplementation_of_implements' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms lastImplementation_of_implements

/-- info: 'Workflow.waitAttestation_line' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitAttestation_line

/-- info: 'Workflow.returnInput_returnInputStep' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInput_returnInputStep

/-- info: 'Workflow.returnAttested_duplicate_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnAttested_duplicate_coverage

/-- info: 'Workflow.taskIndex_of_ids' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms taskIndex_of_ids

/-- info: 'Workflow.taskIndex_found' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms taskIndex_found

/-- info: 'Workflow.failedInputs_found' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms failedInputs_found

/-- info: 'Workflow.enter_shape' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enter_shape

/-- info: 'Workflow.enter_append' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enter_append

/-- info: 'Workflow.returnAttested_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnAttested_returns

/-- info: 'Workflow.returnAttested_places' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnAttested_places

/-- info: 'Workflow.returnAttested_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnAttested_coverage

/-- info: 'Workflow.input_tells_prefix' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms input_tells_prefix

/-- info: 'Workflow.oweFailedFrom_shape' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms oweFailedFrom_shape

/-- info: 'Workflow.returnInputStep_effects' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInputStep_effects

/-- info: 'Workflow.enter_attests' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enter_attests

/-- info: 'Workflow.returnAttested_input_trace' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnAttested_input_trace
/-- info: 'Workflow.returnAttested_held_trace' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnAttested_held_trace
/-- info: 'Workflow.holdInputs_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms holdInputs_frame

/-- info: 'Workflow.returnInputTrace_chain' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInputTrace_chain

/-- info: 'Workflow.oweFailedFrom_none' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms oweFailedFrom_none

/-- info: 'Workflow.oweFailedFrom_last' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms oweFailedFrom_last

/-- info: 'Workflow.oweFailedFrom_last_returned_owe' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms oweFailedFrom_last_returned_owe


end Workflow
