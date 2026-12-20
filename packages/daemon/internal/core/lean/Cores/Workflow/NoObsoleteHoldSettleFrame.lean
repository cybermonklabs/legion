import Cores.Workflow.NoObsoleteHoldCompose
import Cores.Workflow.LackingRules
import Cores.Workflow.EntryZeroRuns
import Cores.Workflow.SettlePasses

/-!
# What the settle's last pass keeps, and what it cannot make true of a task it leaves

The settle's last pass (`returnLacking`, `Step.lean`) decides every task from the state it begins with: it returns each
task `returnsLacking` names and rejoins each task `rejoinsUnread` names (`LackingRules.returnLacking_spec`). A task it
leaves stands as it was, and both answers were false for it in that state. This module shows they stay false in the
state the pass leaves, so `NoObsoleteHoldSettle.lean` can read them there:

- `returnLacking_kept`: the pass keeps whether the plan attests and the evidence, keeps a run of each task and place
  that had one, and keeps every field of every task but its place, state, wait, count of returns and join attempt
  (`erase`);
- `Demoted`: the tasks the pass writes run; `returnsLacking_demoted` and `rejoinsUnread_demoted`: where a pass moves
  only tasks to running, keeping those fields, the answers of a task can only fall. A task that runs holds no task
  that needs it (`inputDone`), passed at no head a join reads (`stepsPassed`), and its needs, line and heads, which the
  readers read, are kept;
- `firstAttesting_ok`: a task with steps, fewer than `2 ^ 62`, has a step at its first attesting place, so the rejoin of
  a task always moves it (`RejoinedBy`).
-/

namespace Workflow.NoObsoleteHold.SettleLeave

open SettleAttest

set_option linter.unusedSimpArgs false

/-! ## The fields the pass keeps -/

/-- A task without the fields the settle's last pass writes: its place, state, wait, count of returns and join
attempt. -/
def erase (u : Task) : Task := { u with «at» := 0, state := default, wait := "", pass := 0, joinAttempt := 0 }

theorem ids_of_erase {a b : List Task} (h : b.map erase = a.map erase) : b.map (·.id) = a.map (·.id) := by
  have := congrArg (List.map Task.id) h
  simpa [List.map_map, Function.comp_def, erase] using this

theorem getD_erase {a b : List Task} (h : b.map erase = a.map erase) (j : Nat) :
    erase (b.getD j default) = erase (a.getD j default) := by
  have h' := congrArg (fun l => l[j]?) h
  simp only [List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  rcases ha : a[j]? with _ | x <;> rcases hb : b[j]? with _ | y <;> simp_all

theorem map_erase_set {l : List Task} {k : Nat} {u : Task} (h : erase u = erase (l.getD k default)) :
    (l.set k u).map erase = l.map erase := by
  rw [List.map_set]
  by_cases hk : k < l.length
  · rw [h]
    apply List.ext_getElem (by simp)
    intro n h1 h2
    by_cases hn : n = k
    · subst hn
      simp [List.getD_eq_getElem?_getD, hk]
    · simp [List.getElem_set, Ne.symm hn]
  · exact List.set_eq_of_length_le (by simpa using hk)

/-! ## The runs the pass keeps -/

/-- Each run of `a` has a run of its task and place in `b`. -/
def RunsGrow (a b : List Run) : Prop := ∀ r ∈ a, ∃ r' ∈ b, r'.task = r.task ∧ r'.place = r.place

theorem RunsGrow.refl (a : List Run) : RunsGrow a a := fun r hr => ⟨r, hr, rfl, rfl⟩

theorem RunsGrow.trans {a b c : List Run} (h1 : RunsGrow a b) (h2 : RunsGrow b c) : RunsGrow a c := by
  intro r hr
  obtain ⟨r1, hr1, ht1, hp1⟩ := h1 r hr
  obtain ⟨r2, hr2, ht2, hp2⟩ := h2 r1 hr1
  exact ⟨r2, hr2, ht2.trans ht1, hp2.trans hp1⟩

/-- `putRun` replaces only a run of the same task, place, role and entry. -/
theorem putRun_grows (runs : List Run) (v : Run) : RunsGrow runs (putRun runs v) := by
  intro r hr
  unfold putRun put
  generalize hb : binarySearchFunc runs v (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then <|
    (compare x.role y.role).then (compare x.entry y.entry)) = p
  obtain ⟨i, found⟩ := p
  dsimp only
  cases found
  · refine ⟨r, ?_, rfl, rfl⟩
    simp only [Bool.false_eq_true, ↓reduceIte]
    rw [← List.take_append_drop i runs] at hr
    rcases List.mem_append.mp hr with h | h
    · exact List.mem_append_left _ h
    · exact List.mem_append_right _ (List.mem_cons_of_mem _ h)
  · simp only [↓reduceIte]
    have hf := binarySearchFunc_found (x := runs) (v := v) (cmp := fun x y => (compare x.task y.task).then <|
      (compare x.place y.place).then <| (compare x.role y.role).then (compare x.entry y.entry)) (by rw [hb])
    rw [hb] at hf
    obtain ⟨hi, heq⟩ := hf
    obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hr
    by_cases hji : j = i
    · subst hji
      simp only [Ordering.then_eq_eq] at heq
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some] at heq
      refine ⟨v, ?_, (Std.LawfulEqOrd.eq_of_compare heq.1).symm, (Std.LawfulEqOrd.eq_of_compare heq.2.1).symm⟩
      rw [List.mem_iff_getElem]
      exact ⟨j, by simpa using hj, by simp⟩
    · refine ⟨runs[j], ?_, rfl, rfl⟩
      rw [List.mem_iff_getElem]
      exact ⟨j, by simpa using hj, by simp [List.getElem_set, Ne.symm hji]⟩

/-- A run of a task's place found in `a` is found in `b`. -/
theorem ran_grows {a b : List Run} (h : RunsGrow a b) {id : String} {p : Int64}
    (hr : (latestRunAt a id p).2 = true) : (latestRunAt b id p).2 = true := by
  rw [EntryZeroRuns.latestRunAt_ran, List.any_eq_true] at hr ⊢
  obtain ⟨r, hr, hp⟩ := hr
  obtain ⟨r', hr', ht, hpl⟩ := h r hr
  refine ⟨r', hr', ?_⟩
  simpa [EntryZeroRuns.atPlace, ht, hpl] using hp

/-! ## What the pass keeps of the state -/

/-- What the settle's last pass keeps from `a` to `b`. -/
structure PassKept (a b : State) : Prop where
  attests : b.attests = a.attests
  evidence : b.evidence = a.evidence
  runs : RunsGrow a.runs b.runs
  tasks : b.tasks.map erase = a.tasks.map erase

theorem PassKept.refl (a : State) : PassKept a a := ⟨rfl, rfl, RunsGrow.refl _, rfl⟩

theorem PassKept.trans {a b c : State} (h1 : PassKept a b) (h2 : PassKept b c) : PassKept a c :=
  ⟨h2.attests.trans h1.attests, h2.evidence.trans h1.evidence, h1.runs.trans h2.runs, h2.tasks.trans h1.tasks⟩

/-- An entry keeps whether the plan attests and the evidence, keeps every run, and writes the entered task alone,
keeping its fields but its wait and state. -/
theorem entry_kept {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) :
    s'.attests = B.s.attests ∧ s'.evidence = B.s.evidence ∧ RunsGrow B.s.runs s'.runs ∧
      ∃ X, s'.tasks = B.s.tasks.set i X ∧ erase X = erase T' := by
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs →
        s'.attests = next.attests ∧ s'.evidence = next.evidence ∧ s'.runs = next.runs ∧ s'.tasks = next.tasks :=
    fun ho => by rw [ho.1]; exact ⟨rfl, rfl, rfl, rfl⟩
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5⟩ := h
  by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
  · obtain ⟨e1, e2, e3, e4⟩ := hout (h1 ha)
    exact ⟨e1, e2, by rw [e3]; exact putRun_grows _ _, T', e4, rfl⟩
  · refine SettleAttest.by_prop (h2 ha)
      (fun hb => And.intro (h3 ha hb) (And.intro (h4 ha hb) (h5 ha hb)))
      (fun ho => ?_) (fun hr => ?_)
    · obtain ⟨e1, e2, e3, e4⟩ := hout ho
      exact ⟨e1, e2, by rw [e3]; exact RunsGrow.refl _, _, e4, rfl⟩
    · obtain ⟨i5, i6, i7⟩ := hr
      refine SettleAttest.by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => ?_) (fun hr => ?_)
      · obtain ⟨e1, e2, e3, e4⟩ := hout ho
        exact ⟨e1, e2, by rw [e3]; exact RunsGrow.refl _, _, e4, rfl⟩
      · obtain ⟨j6, j7⟩ := hr
        refine SettleAttest.by_bool j6 j7 (fun ho => ?_) (fun ho => ?_)
        · obtain ⟨e1, e2, e3, e4⟩ := hout ho
          exact ⟨e1, e2, by rw [e3]; exact RunsGrow.refl _, _, e4, rfl⟩
        · obtain ⟨e1, e2, e3, e4⟩ := hout ho
          exact ⟨e1, e2, by rw [e3]; exact putRun_grows _ _, _, e4, rfl⟩

/-- The return of the task `id` keeps what the pass keeps. -/
theorem returnMoved_kept (p : Stepping) (id : String) (why : FailedInput) (hid : id ∈ p.s.tasks.map (·.id)) :
    PassKept p.s (returnMoved p id why).s := by
  let q := leftFrom p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
    (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default))
  have hq : q.s.attests = p.s.attests ∧ q.s.evidence = p.s.evidence ∧ q.s.runs = p.s.runs ∧
      q.s.tasks = p.s.tasks := by
    dsimp only [q]
    unfold leftFrom
    split <;> simp [mootOwed_eq]
  obtain ⟨hlt, -⟩ := Rows.taskIndex_mem hid
  have hidB : (q.s.tasks.getD (taskIndex p.s.tasks id).1 default).id = (returnedInput p.s id).id := by
    rw [hq.2.2.2]
    rfl
  have hti : (taskIndex q.s.tasks (returnedInput p.s id).id).1 = (taskIndex p.s.tasks id).1 := by
    rw [hq.2.2.2]
    exact Rows.taskIndex_getD_self p.s.tasks id
  have hltq : (taskIndex p.s.tasks id).1 < q.s.tasks.length := by rw [hq.2.2.2]; exact hlt
  obtain ⟨-, -, -, hE⟩ := enters (B := q) hidB hti hltq true default "" default
  obtain ⟨ha, he, hr, X, hX, hXe⟩ := entry_kept hE
  have hE' : PassKept p.s
      (enter { q with s.tasks := q.s.tasks.set (taskIndex p.s.tasks id).1 (returnedInput p.s id) }
        (returnedInput p.s id) true default "" default).s := by
    refine ⟨ha.trans hq.1, he.trans hq.2.1, ?_, ?_⟩
    · rw [← hq.2.2.1]; exact hr
    · rw [hX, hq.2.2.2]
      exact map_erase_set (hXe.trans rfl)
  unfold returnMoved putTask
  dsimp only
  change PassKept p.s (markAgentWait
    { enter { q with s.tasks := q.s.tasks.set (taskIndex p.s.tasks id).1 (returnedInput p.s id) }
        (returnedInput p.s id) true default "" default with
      effects := oweFailedFrom
        (enter { q with s.tasks := q.s.tasks.set (taskIndex p.s.tasks id).1 (returnedInput p.s id) }
          (returnedInput p.s id) true default "" default).effects q.effects.length id why }
    q.effects.length id why).s
  generalize enter { q with s.tasks := q.s.tasks.set (taskIndex p.s.tasks id).1 (returnedInput p.s id) }
    (returnedInput p.s id) true default "" default = E at hE' ⊢
  obtain ⟨ws, hws⟩ := markAgentWait_eq { E with effects := oweFailedFrom E.effects q.effects.length id why }
    q.effects.length id why
  rw [hws]
  exact ⟨hE'.attests, hE'.evidence, hE'.runs, hE'.tasks⟩

/-- The rejoin of the task at `n` keeps what the pass keeps. -/
theorem rejoin_kept (x : Stepping) (n : Nat) : PassKept x.s (rejoinAttester x n).s := by
  by_cases hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true
  · by_cases hi : implements (x.s.tasks.getD n default) = true
    · have : rejoinAttester x n = x := by
        unfold rejoinAttester
        dsimp only [Id.run, pure, bind]
        generalize x.s.tasks.getD n default = T at hi ⊢
        generalize stepAt T (firstAttesting T) = p
        obtain ⟨step, ok⟩ := p
        simp [hi]
      rw [this]
      exact PassKept.refl _
    · rw [rejoin_full x n (by simpa using hi) hok]
      exact ⟨rfl, rfl, RunsGrow.refl _, map_erase_set rfl⟩
  · rw [rejoin_noop x n (by simpa using hok)]
    exact PassKept.refl _

theorem lackingStep_kept (s0 : State) (t : Task) (p : Stepping) (hid : t.id ∈ p.s.tasks.map (·.id)) :
    PassKept p.s (lackingStep s0 t p).s := by
  unfold lackingStep
  split
  · exact returnMoved_kept p t.id _ hid
  · split
    · exact rejoin_kept p _
    · exact PassKept.refl _

/-- The settle's last pass keeps whether the plan attests, the evidence, a run of each task and place that had one,
and every field of every task but its place, state, wait, count of returns and join attempt. -/
theorem returnLacking_kept (st : Stepping) : PassKept st.s (returnLacking st).s := by
  rw [returnLacking_eq]
  split
  · exact PassKept.refl _
  · refine forIn_invariant_mem st.s.tasks st _ (fun p => PassKept st.s p.s) (PassKept.refl _) ?_
    intro t ht p hp
    have hid : t.id ∈ p.s.tasks.map (·.id) := by
      rw [ids_of_erase hp.tasks]
      exact List.mem_map_of_mem ht
    exact hp.trans (lackingStep_kept st.s t p hid)

/-! ## The readers read only the fields the pass keeps, and a task's state -/

theorem taskOf_erase {a b : List Task} (h : b.map erase = a.map erase) (id : String) :
    (taskOf b id).2 = (taskOf a id).2 ∧ erase (taskOf b id).1 = erase (taskOf a id).1 := by
  unfold taskOf
  rw [taskIndex_ids (ids_of_erase h) id]
  generalize taskIndex a id = p
  obtain ⟨i, ok⟩ := p
  cases ok
  · exact ⟨rfl, rfl⟩
  · exact ⟨rfl, getD_erase h i⟩

theorem visitInputs_erase {a b : List Task} (h : b.map erase = a.map erase) :
    ∀ (fuel : Nat) (id : String) (acc : List String × List String),
      visitInputs b fuel id acc = visitInputs a fuel id acc
  | 0, _, _ => rfl
  | fuel + 1, id, (seen, found) => by
    have ih := visitInputs_erase h fuel
    obtain ⟨hok, hv⟩ := taskOf_erase h id
    simp only [visitInputs]
    generalize taskOf b id = p at hok hv
    generalize taskOf a id = q at hok hv
    obtain ⟨u, ok⟩ := p
    obtain ⟨v, ok'⟩ := q
    dsimp only at hok hv ⊢
    subst hok
    have hn : u.needs = v.needs := by have := congrArg Task.needs hv; exact this
    have hl : u.line = v.line := by have := congrArg Task.line hv; exact this
    have himp : implements u = implements v := by unfold implements; rw [hl]
    have hfun : (fun acc need => visitInputs b fuel need acc) = (fun acc need => visitInputs a fuel need acc) := by
      funext acc need; exact ih need acc
    simp only [himp, hn, hfun]

theorem needs_erase {a b : List Task} (h : b.map erase = a.map erase) :
    b.map (fun u => u.needs.length) = a.map (fun u => u.needs.length) := by
  have := congrArg (List.map (fun v : Task => v.needs.length)) h
  simpa [List.map_map, Function.comp_def, erase] using this

theorem implementationInputs_erase {a b : List Task} (h : b.map erase = a.map erase) (t : Task) :
    implementationInputs b t = implementationInputs a t := by
  have hfuel : needsFuel b t = needsFuel a t := by unfold needsFuel; rw [needs_erase h]
  unfold implementationInputs
  simp only [hfuel, visitInputs_erase h]
  congr 1
  congr 1
  funext s
  congr 1
  exact forIn_congr_ids (ids_of_erase h) _ _ fun u v r huv => by simp only [huv]

theorem visitReads_erase {a b : List Task} (h : b.map erase = a.map erase) («to» : String) :
    ∀ (fuel : Nat) (id : String) (seen : List String),
      visitReads b «to» fuel id seen = visitReads a «to» fuel id seen
  | 0, _, _ => rfl
  | fuel + 1, id, seen => by
    have ih := visitReads_erase h «to» fuel
    obtain ⟨hok, hv⟩ := taskOf_erase h id
    simp only [visitReads]
    generalize taskOf b id = p at hok hv
    generalize taskOf a id = q at hok hv
    obtain ⟨u, ok⟩ := p
    obtain ⟨v, ok'⟩ := q
    dsimp only at hok hv ⊢
    subst hok
    have hn : u.needs = v.needs := by have := congrArg Task.needs hv; exact this
    simp only [ih, hn]

theorem reads_erase {a b : List Task} (h : b.map erase = a.map erase) («from» «to» : String) :
    reads b «from» «to» = reads a «from» «to» := by
  unfold reads
  rw [needs_erase h, visitReads_erase h]

/-- `b` is `a` with some tasks moved to running, each keeping every field but its place, state, wait, count of returns
and join attempt. -/
def Demoted (a b : List Task) : Prop :=
  b.map erase = a.map erase ∧ ∀ j, b.getD j default = a.getD j default ∨ (b.getD j default).state = TaskRunning

theorem taskOf_demoted {a b : List Task} (h : Demoted a b) (id : String) :
    (taskOf b id).2 = (taskOf a id).2 ∧
      ((taskOf b id).1 = (taskOf a id).1 ∨ (taskOf b id).1.state = TaskRunning) := by
  unfold taskOf
  rw [taskIndex_ids (ids_of_erase h.1) id]
  generalize taskIndex a id = p
  obtain ⟨i, ok⟩ := p
  cases ok
  · exact ⟨rfl, Or.inl rfl⟩
  · exact ⟨rfl, h.2 i⟩

theorem stepsPassed_running {u : Task} (h : u.state = TaskRunning) : stepsPassed u = false := by
  unfold stepsPassed
  rw [h]
  decide

/-- A running task holds no task that needs it. -/
theorem inputDone_running {u : Task} (h : u.state = TaskRunning) : inputDone u = false := by
  have e1 : (TaskRunning == TaskVerifying) = false := by decide
  have e2 : (TaskRunning == TaskDone) = false := by decide
  unfold inputDone isDone standsOnMain
  rw [stepsPassed_running h, h, e1, e2]
  rfl

theorem inputsDone_demoted {a b : List Task} (h : Demoted a b) (t : Task) (hb : inputsDone b t = true) :
    inputsDone a t = true := by
  unfold inputsDone at hb ⊢
  rw [List.all_eq_true] at hb ⊢
  intro id hid
  have hi := hb id hid
  obtain ⟨hok, hu | hr⟩ := taskOf_demoted h id
  · rw [← hok, ← hu]
    exact hi
  · rw [inputDone_running hr, Bool.and_false] at hi
    exact absurd hi (by decide)

/-- Two loops that agree at each element but the bad ones, where the first stops with `d` of its state: they end
alike, or the first stops so. -/
theorem forIn_sim {α σ : Type} (l : List α) (f g : α → σ → Id (ForInStep σ)) (bad : α → Prop) (d : σ → σ)
    (hfg : ∀ x ∈ l, ∀ r, ¬ bad x → f x r = g x r)
    (hbad : ∀ x ∈ l, ∀ r, bad x → f x r = pure (ForInStep.done (d r))) :
    ∀ init, forIn l init f = forIn l init g ∨ ∃ r, forIn l init f = d r := by
  induction l with
  | nil => intro init; exact Or.inl rfl
  | cons x xs ih =>
    intro init
    have ih := ih (fun y hy => hfg y (List.mem_cons_of_mem _ hy)) (fun y hy => hbad y (List.mem_cons_of_mem _ hy))
    rw [List.forIn_cons, List.forIn_cons]
    by_cases hx : bad x
    · rw [hbad x List.mem_cons_self init hx]
      exact Or.inr ⟨init, rfl⟩
    · rw [hfg x List.mem_cons_self init hx]
      generalize g x init = m
      cases m with
      | done y => exact Or.inl rfl
      | yield y =>
        rcases ih y with e | ⟨r, e⟩
        · exact Or.inl e
        · exact Or.inr ⟨r, e⟩

/-- One pass of `joinInputs`' loop, as Lean compiles it. -/
abbrev joinBody (tasks : List Task) (t : Task) (id : String) (r : Option (List Input × Bool) × List Input) :
    Id (ForInStep (Option (List Input × Bool) × List Input)) :=
  if (!(taskOf tasks id).2 || !stepsPassed (taskOf tasks id).1 || (taskOf tasks id).1.passedHead == "") = true then
    pure (ForInStep.done (some ([], false), r.2))
  else if (t.needs.contains id && (taskOf tasks id).1.joinedHead != "" &&
      (taskOf tasks id).1.joinedHead != (taskOf tasks id).1.passedHead) = true then
    pure (ForInStep.yield (none, putInput (putInput r.2 { key := id, head := (taskOf tasks id).1.passedHead })
      { key := "work:" ++ id, head := (taskOf tasks id).1.joinedHead }))
  else pure (ForInStep.yield (none, putInput r.2 { key := id, head := (taskOf tasks id).1.passedHead }))

/-- What `joinInputs` answers from its loop's state. -/
def joinOut (r : Option (List Input × Bool) × List Input) : List Input × Bool :=
  match r.1 with
  | some v => v
  | none => (r.2, true)

theorem joinInputs_eq (tasks : List Task) (t : Task) :
    joinInputs tasks t =
      joinOut (forIn (m := Id) (t.needs ++ implementationInputs tasks t)
        ((none : Option (List Input × Bool)), ([] : List Input)) (joinBody tasks t)) := by
  unfold joinInputs
  simp only [Id.run_bind]
  generalize forIn (m := Id) (t.needs ++ implementationInputs tasks t)
    ((none : Option (List Input × Bool)), ([] : List Input)) (joinBody tasks t) = F
  obtain ⟨o, n⟩ := F
  cases o <;> rfl

/-- Where a join is ready over the tasks the pass leaves, it reads them as the pass found them: each input it reads
passed, so the pass did not move it. -/
theorem joinInputs_demoted {a b : List Task} (h : Demoted a b) (t : Task) (hr : (joinInputs b t).2 = true) :
    joinInputs b t = joinInputs a t := by
  have hI := implementationInputs_erase h.1 t
  have hfg : ∀ id ∈ t.needs ++ implementationInputs a t, ∀ r, ¬ taskOf b id ≠ taskOf a id →
      joinBody b t id r = joinBody a t id r := by
    intro id _ r hne
    have hne' : taskOf b id = taskOf a id := Classical.not_not.mp hne
    unfold joinBody
    rw [hne']
  have hbad : ∀ id ∈ t.needs ++ implementationInputs a t, ∀ r, taskOf b id ≠ taskOf a id →
      joinBody b t id r = pure (ForInStep.done (some ([], false), r.2)) := by
    intro id _ r hne
    obtain ⟨hok, hu | hrun⟩ := taskOf_demoted h id
    · exact absurd (Prod.ext hu hok) hne
    · unfold joinBody
      simp [stepsPassed_running hrun]
  rw [joinInputs_eq, hI] at hr
  rw [joinInputs_eq, joinInputs_eq, hI]
  rcases forIn_sim (t.needs ++ implementationInputs a t) (joinBody b t) (joinBody a t)
      (fun id => taskOf b id ≠ taskOf a id) (fun r => (some ([], false), r.2)) hfg hbad
      ((none : Option (List Input × Bool)), ([] : List Input)) with e | ⟨r, e⟩
  · rw [e]
  · rw [e] at hr
    simp [joinOut] at hr

theorem joinedCurrent_of_eq {a b : List Task} {t : Task} (h : joinInputs b t = joinInputs a t) :
    joinedCurrent b t = joinedCurrent a t := by
  unfold joinedCurrent
  rw [h]

theorem cah_dir {s1 s2 : State} {t : Task} (he : s1.evidence = s2.evidence)
    (hI : implementationInputs s1.tasks t = implementationInputs s2.tasks t)
    (hR : ∀ x y, reads s1.tasks x y = reads s2.tasks x y)
    (hT : ∀ id, (taskOf s1.tasks id).2 = (taskOf s2.tasks id).2 ∧
      (taskOf s1.tasks id).1.passedHead = (taskOf s2.tasks id).1.passedHead)
    (h2 : containsAttestationHeads s2 t = true) : containsAttestationHeads s1 t = true := by
  apply LackingRules.containsAttestationHeads_of
  intro x hx hin hp hr hok hph
  exact OwnHeadRead.containsAttestationHeads_spec h2 x (he ▸ hx) (hI ▸ hin) hp (by rw [← hR]; exact hr)
    (by rw [← (hT _).1]; exact hok) (by rw [← (hT _).2]; exact hph)

/-- The read of the attestation heads reads the evidence and the fields the pass keeps. -/
theorem cah_erase {sa sb : State} (he : sb.evidence = sa.evidence) (h : sb.tasks.map erase = sa.tasks.map erase)
    (t : Task) : containsAttestationHeads sb t = containsAttestationHeads sa t := by
  have hT : ∀ id, (taskOf sb.tasks id).2 = (taskOf sa.tasks id).2 ∧
      (taskOf sb.tasks id).1.passedHead = (taskOf sa.tasks id).1.passedHead := fun id =>
    ⟨(taskOf_erase h id).1, by have := congrArg Task.passedHead (taskOf_erase h id).2; exact this⟩
  rw [Bool.eq_iff_iff]
  constructor
  · exact cah_dir he.symm (implementationInputs_erase h t).symm (fun x y => (reads_erase h x y).symm)
      (fun id => ⟨(hT id).1.symm, (hT id).2.symm⟩)
  · exact cah_dir he (implementationInputs_erase h t) (reads_erase h) hT

/-- What the pass keeps of the state, read as the readers read it. -/
structure Moved (sa sb : State) : Prop where
  attests : sb.attests = sa.attests
  evidence : sb.evidence = sa.evidence
  runs : RunsGrow sa.runs sb.runs
  demoted : Demoted sa.tasks sb.tasks

/-- The heads needed by a read depend on the evidence and the task fields the last pass keeps. -/
theorem neededHeads_erase {sa sb : State} (he : sb.evidence = sa.evidence)
    (h : sb.tasks.map erase = sa.tasks.map erase) (t : Task) :
    neededAttestationHeads sb t = neededAttestationHeads sa t := by
  have hI := implementationInputs_erase h t
  have hR : ∀ x y, reads sb.tasks x y = reads sa.tasks x y := reads_erase h
  have hok : ∀ id, (taskOf sb.tasks id).2 = (taskOf sa.tasks id).2 := fun id => (taskOf_erase h id).1
  have hph : ∀ id, (taskOf sb.tasks id).1.passedHead = (taskOf sa.tasks id).1.passedHead := fun id => by
    have hv := congrArg Task.passedHead (taskOf_erase h id).2
    exact hv
  unfold neededAttestationHeads
  simp only [Id.run, hI, hR, hok, hph, he]

/-- A read whose inputs are ready has a ready join. -/
theorem joinReady_of_readInputs {s : State} {t : Task} (h : (readInputs s t).2 = true) :
    (joinInputs s.tasks t).2 = true := by
  unfold readInputs at h
  generalize joinInputs s.tasks t = p at h ⊢
  obtain ⟨inputs, ready⟩ := p
  cases ready
  · simp [Id.run] at h
  · rfl

/-- Once the later join is ready, its read compares the same inputs as before the pass. -/
theorem readInputs_moved {sa sb : State} (h : Moved sa sb) (t : Task)
    (hb : (readInputs sb t).2 = true) : readInputs sb t = readInputs sa t := by
  have hj := joinInputs_demoted h.demoted t (joinReady_of_readInputs hb)
  have hn := neededHeads_erase h.evidence h.demoted.1 t
  unfold readInputs
  simp only [Id.run, hj, hn]

/-- The standing of a ready read is unchanged when the last pass moves other tasks. -/
theorem readStands_moved {sa sb : State} (h : Moved sa sb) (t : Task)
    (hb : (readInputs sb t).2 = true) : readStands sb t = readStands sa t := by
  unfold readStands
  rw [readInputs_moved h t hb]

theorem readLacksInput_moved {sa sb : State} (h : Moved sa sb) (t : Task) (hb : readLacksInput sb t = true) :
    readLacksInput sa t = true := by
  unfold readLacksInput at hb ⊢
  simp only [Bool.and_eq_true] at hb ⊢
  obtain ⟨⟨⟨h1, h2⟩, h3⟩, h4⟩ := hb
  have hready : (readInputs sb t).2 = true := by
    unfold readStands at h3
    simp only [Bool.and_eq_true] at h3
    exact h3.1.1.1
  have hJ := joinInputs_demoted h.demoted t (joinReady_of_readInputs hready)
  refine ⟨⟨⟨h1, inputsDone_demoted h.demoted t h2⟩, ?_⟩, ?_⟩
  · rw [← readStands_moved h t hready]; exact h3
  · rw [← joinedCurrent_of_eq hJ, ← cah_erase h.evidence h.demoted.1 t]
    exact h4

theorem unreadable_moved {sa sb : State} (h : Moved sa sb) (t : Task) (hb : unreadable sb t = true) :
    unreadable sa t = true := by
  unfold unreadable at hb ⊢
  simp only [Bool.and_eq_true, Bool.not_eq_true'] at hb ⊢
  obtain ⟨⟨⟨h1, hready⟩, hread⟩, hrun⟩ := hb
  have hri := readInputs_moved h t hready
  have hrs := readStands_moved h t hready
  refine ⟨⟨⟨inputsDone_demoted h.demoted t h1, ?_⟩, ?_⟩, ?_⟩
  · rw [← hri]; exact hready
  · rw [← hrs]; exact hread
  · cases hc : (latestRunAt sa.runs t.id t.«at»).2
    · rfl
    · rw [ran_grows h.runs hc] at hrun
      exact absurd hrun (by decide)

/-- Where a pass moves tasks only to running, keeping the rest, it returns no task it would not have returned. -/
theorem returnsLacking_moved {sa sb : State} (h : Moved sa sb) (t : Task) (hb : returnsLacking sb t = true) :
    returnsLacking sa t = true := by
  unfold returnsLacking at hb ⊢
  rw [h.attests] at hb
  simp only [Bool.and_eq_true, Bool.or_eq_true] at hb ⊢
  obtain ⟨⟨⟨h1, h2⟩, h3⟩, h4 | ⟨h5, h6⟩⟩ := hb
  · exact ⟨⟨⟨h1, h2⟩, h3⟩, Or.inl (readLacksInput_moved h t h4)⟩
  · exact ⟨⟨⟨h1, h2⟩, h3⟩, Or.inr ⟨h5, unreadable_moved h t h6⟩⟩

/-- Where a pass moves tasks only to running, keeping the rest, it rejoins no task it would not have rejoined. -/
theorem rejoinsUnread_moved {sa sb : State} (h : Moved sa sb) (t : Task) (hb : rejoinsUnread sb t = true) :
    rejoinsUnread sa t = true := by
  unfold rejoinsUnread at hb ⊢
  rw [h.attests] at hb
  simp only [Bool.and_eq_true] at hb ⊢
  obtain ⟨⟨⟨⟨h1, h2⟩, h3⟩, h4⟩, h5⟩ := hb
  exact ⟨⟨⟨⟨h1, h2⟩, h3⟩, h4⟩, unreadable_moved h t h5⟩

/-! ## The first attesting place -/

/-- One pass of `firstAttesting`'s loop, as Lean compiles it. -/
abbrev attestBody (step : LineStep) (r : Option Int64 × Int64) : Id (ForInStep (Option Int64 × Int64)) :=
  if step.attests = true then pure (ForInStep.done (some r.2, r.2)) else pure (ForInStep.yield (none, r.2 + 1))

theorem attest_loop : ∀ (l : List LineStep) (k : Nat),
    (forIn l ((none : Option Int64), Int64.ofNat (k + 1)) attestBody).1 = none ∨
      ∃ i < l.length,
        (forIn l ((none : Option Int64), Int64.ofNat (k + 1)) attestBody).1 = some (Int64.ofNat (k + i + 1))
  | [], _ => Or.inl rfl
  | s :: rest, k => by
    rw [List.forIn_cons]
    by_cases hs : s.attests = true
    · right
      refine ⟨0, by simp, ?_⟩
      simp only [attestBody, hs, ↓reduceIte]
      rfl
    · have hb : attestBody s ((none : Option Int64), Int64.ofNat (k + 1)) =
          pure (ForInStep.yield (none, Int64.ofNat (k + 1 + 1))) := by
        simp only [attestBody, hs, Bool.false_eq_true, ↓reduceIte, Rows.ofNat_succ]
      rw [hb]
      rcases attest_loop rest (k + 1) with e | ⟨i, hi, e⟩
      · exact Or.inl e
      · right
        refine ⟨i + 1, by simp only [List.length_cons]; omega, ?_⟩
        exact e.trans (by rw [show k + 1 + i + 1 = k + (i + 1) + 1 by omega])

/-- A task whose line has a step, and fewer than `2 ^ 62`, has a step at its first attesting place. -/
theorem firstAttesting_ok (t : Task) (h0 : 0 < t.line.length) (hN : t.line.length < 2 ^ 62) :
    (stepAt t (firstAttesting t)).2 = true := by
  have hf : firstAttesting t =
      (forIn (m := Id) t.line ((none : Option Int64), (1 : Int64)) attestBody).1.getD 1 := by
    unfold firstAttesting
    simp only [Id.run_bind]
    generalize forIn (m := Id) t.line ((none : Option Int64), (1 : Int64)) attestBody = F
    obtain ⟨o, n⟩ := F
    cases o <;> rfl
  have h1 : (1 : Int64) = Int64.ofNat (0 + 1) := rfl
  rw [hf, h1]
  rcases attest_loop t.line 0 with e | ⟨i, hi, e⟩
  · rw [e]
    show (stepAt t (Int64.ofNat (0 + 1))).2 = true
    rw [Rows.stepAt_place t h0 hN]
  · rw [e, Option.getD_some, Nat.zero_add, Rows.stepAt_place t hi hN]

/-- info: 'Workflow.NoObsoleteHold.SettleLeave.ids_of_erase' depends on axioms: [propext] -/
#guard_msgs in #print axioms ids_of_erase
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.getD_erase' depends on axioms: [propext] -/
#guard_msgs in #print axioms getD_erase
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.map_erase_set' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms map_erase_set
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.RunsGrow.refl' does not depend on any axioms -/
#guard_msgs in #print axioms RunsGrow.refl
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.RunsGrow.trans' does not depend on any axioms -/
#guard_msgs in #print axioms RunsGrow.trans
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.putRun_grows' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms putRun_grows
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.ran_grows' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ran_grows
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.PassKept.refl' does not depend on any axioms -/
#guard_msgs in #print axioms PassKept.refl
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.PassKept.trans' does not depend on any axioms -/
#guard_msgs in #print axioms PassKept.trans
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.entry_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entry_kept
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.returnMoved_kept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms returnMoved_kept
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.rejoin_kept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rejoin_kept
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.lackingStep_kept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms lackingStep_kept
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.returnLacking_kept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms returnLacking_kept
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.taskOf_erase' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms taskOf_erase
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.visitInputs_erase' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms visitInputs_erase
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.needs_erase' depends on axioms: [propext] -/
#guard_msgs in #print axioms needs_erase
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.implementationInputs_erase' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms implementationInputs_erase
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.visitReads_erase' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms visitReads_erase
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.reads_erase' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms reads_erase
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.taskOf_demoted' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms taskOf_demoted
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.stepsPassed_running' does not depend on any axioms -/
#guard_msgs in #print axioms stepsPassed_running
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.inputDone_running' does not depend on any axioms -/
#guard_msgs in #print axioms inputDone_running
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.inputsDone_demoted' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms inputsDone_demoted
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.forIn_sim' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms forIn_sim
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.joinInputs_eq' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms joinInputs_eq
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.joinInputs_demoted' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms joinInputs_demoted
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.joinedCurrent_of_eq' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms joinedCurrent_of_eq
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.cah_dir' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cah_dir
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.cah_erase' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cah_erase
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.neededHeads_erase' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms neededHeads_erase
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.joinReady_of_readInputs' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms joinReady_of_readInputs
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.readInputs_moved' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms readInputs_moved
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.readStands_moved' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms readStands_moved
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.readLacksInput_moved' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms readLacksInput_moved
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.unreadable_moved' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms unreadable_moved
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.returnsLacking_moved' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms returnsLacking_moved
/--
info: 'Workflow.NoObsoleteHold.SettleLeave.rejoinsUnread_moved' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rejoinsUnread_moved
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.attest_loop' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms attest_loop
/-- info: 'Workflow.NoObsoleteHold.SettleLeave.firstAttesting_ok' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms firstAttesting_ok

end Workflow.NoObsoleteHold.SettleLeave
