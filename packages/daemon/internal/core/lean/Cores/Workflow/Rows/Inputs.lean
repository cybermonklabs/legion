import Cores.Workflow.Rows.StartsExact
import Cores.Workflow.Rows.EnterFields
import Cores.Workflow.Rows.LastImpl

/-!
# What a return of an input writes

`returnInput` (`Step.lean`) sends one input back to its last implementing place; `returnInputs` does
so for each input of a list that passed. `returnInput_spec` says what one return leaves: the input
stands at the place, its count of returns raised, no other task changed, and the input's start owed
or held. `returnInputs_spec` lifts that over the list, for a state whose task ids are distinct.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-- A step of the type implementation is a step place: never the acceptance, the retro or the merge.
The adapter sets `Implements` only on a step place (`corerun/workflowcore/line.go`, `lineSteps`). -/
def ImplementsAtSteps (u : Task) : Prop :=
  ∀ step ∈ u.line, step.implements = true →
    step.phase ≠ Accepting ∧ step.phase ≠ Retro ∧ step.phase ≠ Merging

/-- Plan intake refuses a group of joined steps that holds a step of the type implementation (INFRA-3570: the
implementer joins no group): such a step is not joined to the step before it, and the step after it is not joined to
it. -/
def JoinsApart (u : Task) : Prop :=
  ∀ j, j < u.line.length → (u.line.getD j default).implements = true →
    (u.line.getD j default).together = false ∧ (u.line.getD (j + 1) default).together = false

instance (u : Task) : Decidable (JoinsApart u) := by unfold JoinsApart; infer_instance

/-- A task whose line keeps its implementation steps apart stands in no group at a step of the type implementation. -/
theorem grouped_at_implementation {u : Task} (hj : JoinsApart u) (hN : u.line.length < 2 ^ 62)
    (hi : (stepAt u u.«at»).1.implements = true) : grouped u = false := by
  by_cases hc : (u.«at» < 1 || u.«at» > Int64.ofNat u.line.length) = true
  · simp only [stepAt, hc, ↓reduceIte] at hi
    exact absurd hi (by decide)
  simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, Int64.not_lt] at hc
  rw [Int64.le_iff_toInt_le, Int64.le_iff_toInt_le, Int64.toInt_ofNat_of_lt (by omega)] at hc
  have h1 : (1 : Int64).toInt = 1 := by decide
  rw [h1] at hc
  obtain ⟨n, hn⟩ := Int.eq_ofNat_of_zero_le (show 0 ≤ u.«at».toInt by omega)
  have hat : u.«at» = Int64.ofNat ((n - 1) + 1) := by
    apply Int64.toInt_inj.mp
    rw [ofNat_toInt (by omega), hn]
    omega
  have hjl : n - 1 < u.line.length := by omega
  have hstep := stepAt_place u hjl hN
  rw [← hat] at hstep
  rw [hstep] at hi
  obtain ⟨ht1, ht2⟩ := hj (n - 1) hjl hi
  refine grouped_alone (by rw [hstep]; exact ht1) ?_
  rw [hat, ofNat_succ]
  by_cases hnext : n - 1 + 1 < u.line.length
  · rw [stepAt_place u hnext hN]
    exact ht2
  · have hgt : Int64.ofNat (n - 1 + 1 + 1) > Int64.ofNat u.line.length := by
      show Int64.ofNat u.line.length < Int64.ofNat (n - 1 + 1 + 1)
      rw [Int64.lt_iff_toInt_lt, ofNat_toInt (by omega), ofNat_toInt (by omega)]
      omega
    simp only [stepAt, hgt, decide_true, Bool.or_true, ↓reduceIte]
    rfl

/-! ## One input -/

/-- `returnInput` from where it has the input it writes: it writes `input` at `id`'s index, enters it
moved back and marks failed by `why` its start owed or held at its place (`input.«at»`, the place the return puts it
at; Go's 977ea3c3). -/
def inputTail (st : Stepping) (id : String) (input : Task) (why : FailedInput) (carried : Handoff) :
    Stepping := Id.run do
  let mut st := { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks id).1 input }
  let owed := st.effects.length
  st := enter st input true carried "" default
  st := { st with effects := oweFailedFrom st.effects owed id input.«at» why }
  for e in (st.effects.drop owed).reverse do
    if (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id && e.owe.place == input.«at» then
      if e.kind == EffectAwaitAgent then st := setAgentWaitFailure st e.id why
      break
  return st

/-- `returnInput` is the withdrawal of the place the input leaves (`leftFrom`, LEGION 2026-12-19 04:37:14Z), then its
tail. -/
theorem returnInput_eq (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff) :
    returnInput st id place why carried =
      let X := st.s.tasks.getD (taskIndex st.s.tasks id).1 default
      inputTail (leftFrom st X place) id { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1 }
        why carried := by
  unfold returnInput inputTail
  simp only [Id.run_bind, id_pure, id_run, id_bind, leftFrom_tasks]

theorem setAgentWaitFailure_tasks (st : Stepping) (ep : Core.EffectID) (why : FailedInput) :
    (setAgentWaitFailure st ep why).s.tasks = st.s.tasks ∧ (setAgentWaitFailure st ep why).effects = st.effects := by
  unfold setAgentWaitFailure
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  split
  · rename_i r heq
    exact (forIn_inv (β := Option Stepping × Nat) _ _ _
      (fun q => ∀ r, q.1 = some r → r.s.tasks = st.s.tasks ∧ r.effects = st.effects)
      (fun r h => by cases h)
      (fun w q _ r hr => by
        revert hr
        split
        · intro hr
          simp only [ForInStep.val, Option.some.injEq] at hr
          subst hr
          exact ⟨rfl, rfl⟩
        · intro hr
          simp [ForInStep.val] at hr)) r heq
  · exact ⟨rfl, rfl⟩

/-- Marking an owed start failed keeps every count of effects that reads only their kind and task. -/
theorem countP_oweFailedFrom (p : Effect → Bool) (hp : ∀ (e : Effect) (w : FailedInput), p { e with owe.failed := w } = p e)
    (effects : List Effect) (from_ : Nat) (id : String) {place : Int64} (why : FailedInput) :
    (oweFailedFrom effects from_ id place why).countP p = effects.countP p := by
  unfold oweFailedFrom
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  split
  · rfl
  · exact countP_set_same p _ _ _ (hp _ why)

theorem isStart_failed (i : String) (e : Effect) (w : FailedInput) :
    isStart i { e with owe.failed := w } = isStart i e := rfl

/-- `leftFrom` appends only moots, so it keeps every count of an effect no moot is. -/
theorem count_leftFrom (p : Effect → Bool) (hm : ∀ e : Effect, e.kind = EffectMoot → p e = false)
    (st : Stepping) (T : Task) (P : Int64) : count p (leftFrom st T P) = count p st := by
  unfold leftFrom
  split
  · exact count_mootOwed p hm _ _ _
  · rfl

/-- What one input's tail leaves, for an input that stands in no group (an input goes back to a step of the type
implementation, which plan intake keeps out of every group): only the input's index written, its key the one it was
written with, the input's start owed or held, and no task's start removed. -/
theorem inputTail_spec (st : Stepping) (id : String) (input : Task) (why : FailedInput) (carried : Handoff)
    (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id) (hin : input.id = id)
    (hG : grouped input = false)
    (ha : (stepAt input input.«at»).1.phase ≠ Accepting) (hr : (stepAt input input.«at»).1.phase ≠ Retro)
    (hm : (stepAt input input.«at»).1.phase ≠ Merging) :
    let out := inputTail st id input why carried
    Frame k (putTask st.s.tasks k input) out.s.tasks ∧ key (out.s.tasks.getD k default) = key input ∧
      starts id st < starts id out ∧ (∀ i, starts i st ≤ starts i out) ∧
      Entered input (out.s.tasks.getD k default) := by
  intro out
  let st1 : Stepping := { st with s.tasks := putTask st.s.tasks k input }
  have hids : st1.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_put (by rw [hid, hin])
  have hidx : (taskIndex st1.s.tasks input.id).1 = k := by rw [taskIndex_of_ids _ hids, hin, hkk]
  have hget : st1.s.tasks.getD k default = input := by
    show (putTask st.s.tasks k input).getD k default = input
    simp [putTask, List.getD_eq_getElem?_getD, hk]
  have hkey : key input = key (st1.s.tasks.getD (taskIndex st1.s.tasks input.id).1 default) := by rw [hidx, hget]
  have hframe := enter_frame st1 input true carried "" default hkey
  rw [hidx] at hframe
  have hst := enter_starts st1 input true carried "" default hkey hG ha hr hm
  have hge := fun i => starts_enter_ge i st1 input true carried "" default
  have hent := enter_fields st1 input true carried "" default k hidx
    (by show k < (putTask st.s.tasks k input).length; simp [putTask, hk]) hget hr hm
  rw [hin] at hst
  let st2 := enter st1 input true carried "" default
  let st3 : Stepping := { st2 with effects := oweFailedFrom st2.effects st1.effects.length id input.«at» why }
  have h3s : ∀ i, starts i st3 = starts i st2 := fun i => countP_oweFailedFrom (isStart i) (isStart_failed i) _ _ _ _
  -- the search for the input's owed start writes no task and no effect
  have hS : ∀ (L : List Effect) (f : Effect → Stepping → Id (ForInStep Stepping)),
      (∀ e r, (ForInStep.val (f e r)).s.tasks = r.s.tasks ∧ (ForInStep.val (f e r)).effects = r.effects) →
      (Id.run (forIn L st3 f)).s.tasks = st3.s.tasks ∧ (Id.run (forIn L st3 f)).effects = st3.effects := by
    intro L f hf
    exact forIn_inv (β := Stepping) L st3 f (fun r => r.s.tasks = st3.s.tasks ∧ r.effects = st3.effects) ⟨rfl, rfl⟩
      (fun e r hr => ⟨(hf e r).1.trans hr.1, (hf e r).2.trans hr.2⟩)
  let L := (st3.effects.drop st1.effects.length).reverse
  let f : Effect → Stepping → Id (ForInStep Stepping) := fun e r =>
    if ((e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id && e.owe.place == input.«at») =
        true then
      if (e.kind == EffectAwaitAgent) = true then pure (ForInStep.done (setAgentWaitFailure r e.id why))
      else pure (ForInStep.done r)
    else pure (ForInStep.yield r)
  have hout : out = Id.run (forIn L st3 f) := by
    simp only [out, inputTail, Id.run_bind, id_pure, id_run, id_bind, hkk]
    rfl
  have hf : ∀ e r, (ForInStep.val (f e r)).s.tasks = r.s.tasks ∧ (ForInStep.val (f e r)).effects = r.effects := by
    intro e r
    simp only [f]
    split
    · split
      · exact setAgentWaitFailure_tasks r e.id why
      · exact ⟨rfl, rfl⟩
    · exact ⟨rfl, rfl⟩
  obtain ⟨hXt, hXe⟩ := hS L f hf
  rw [hout]
  generalize hX : Id.run (forIn L st3 f) = X at hXt hXe ⊢
  have hXs : ∀ i, starts i X = starts i st3 := fun i => by
    show X.effects.countP (isStart i) = st3.effects.countP (isStart i); rw [hXe]
  simp only [starts] at hXs h3s hst hge ⊢
  have h1s : ∀ i, count (isStart i) st1 = count (isStart i) st := fun _ => rfl
  have h3t : st3.s.tasks = st2.s.tasks := rfl
  refine ⟨?_, ?_, ?_, fun i => ?_, ?_⟩
  · rw [hXt, h3t]; exact hframe
  · rw [hXt, h3t, hframe.key_eq k, hget]
  · rw [hXs, h3s, ← h1s]; exact hst
  · rw [hXs, h3s, ← h1s]; exact hge i
  · rw [hXt, h3t]; exact hent

theorem stepAt_congr {a b : Task} (hl : a.line = b.line) (p : Int64) : stepAt a p = stepAt b p := by
  unfold stepAt; rw [hl]

/-- `u` is the returned input `X` as its entry leaves it: running or waiting on its children, with no wait or
the agent's wait, its passed head kept. -/
def InputEntered (X u : Task) : Prop :=
  u.passedHead = X.passedHead ∧ (u.state = TaskRunning ∨ u.state = TaskAwaitingChildren) ∧
    (u.wait = "" ∨ u.wait = WaitAgent)

/-- A task whose line keeps its implementation steps apart, moved to its last implementing place, stands in no
group. -/
theorem grouped_lastImplementation {X : Task} (hj : JoinsApart X) (hN : X.line.length < 2 ^ 62)
    (h0 : lastImplementation X ≠ 0) : grouped { X with «at» := lastImplementation X } = false :=
  grouped_at_implementation (u := { X with «at» := lastImplementation X }) hj hN
    ((lastImplementation_spec X hN).1 h0).2

/-- One input's return, to a place where it stands in no group: only its index written, there at `place` with its
count of returns raised, on its line; its start owed or held; no start removed. -/
theorem returnInput_spec (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff)
    (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id)
    (hG : grouped { st.s.tasks.getD k default with «at» := place } = false)
    (ha : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Accepting)
    (hr : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Retro)
    (hm : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Merging) :
    let out := returnInput st id place why carried
    let X := st.s.tasks.getD k default
    out.s.tasks.length = st.s.tasks.length ∧
      (∀ j, j ≠ k → out.s.tasks.getD j default = st.s.tasks.getD j default) ∧
      key (out.s.tasks.getD k default) = (X.id, place, X.pass + 1, X.line) ∧
      starts id st < starts id out ∧ (∀ i, starts i st ≤ starts i out) ∧
      InputEntered X (out.s.tasks.getD k default) := by
  intro out X
  have heq := returnInput_eq st id place why carried
  rw [hkk] at heq
  let X1 : Task := { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1 }
  have hout : out = inputTail (leftFrom st X place) id X1 why carried := heq
  have hLt : (leftFrom st X place).s.tasks = st.s.tasks := leftFrom_tasks st X place
  have hLs : ∀ i, count (isStart i) (leftFrom st X place) = count (isStart i) st := fun i =>
    count_leftFrom _ (moot_not_start i) st X place
  generalize hLdef : leftFrom st X place = L at hout hLt hLs
  have hs : stepAt X1 X1.«at» = stepAt X place := rfl
  obtain ⟨hfr, hkey, hst, hge, hent⟩ := inputTail_spec L id X1 why carried k (by rw [hLt]; exact hkk)
    (by rw [hLt]; exact hk) (by rw [hLt]; exact hid) hid
    (by rw [grouped_congr (u := X1) (t := { X with «at» := place }) rfl rfl]; exact hG)
    (by rw [hs]; exact ha) (by rw [hs]; exact hr) (by rw [hs]; exact hm)
  rw [← hout, hLt] at hfr
  rw [← hout] at hkey hst hge hent
  simp only [starts] at hst hge ⊢
  refine ⟨?_, fun j hj => ?_, ?_, by rw [← hLs]; exact hst, fun i => by rw [← hLs]; exact hge i, ?_⟩
  · rw [hfr.1]; simp [putTask]
  · rw [hfr.2.1 j hj]
    simp [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj)]
  · rw [hkey]
    rfl
  · exact hent

/-! ## Every input of a list -/

/-- A loop whose every pass goes on, read over the part of the list done so far. -/
theorem forIn_prefix {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β)) (P : List α → β → Prop)
    (h0 : P [] init)
    (hs : ∀ done a rest b, l = done ++ a :: rest → P done b → ∃ b', f a b = ForInStep.yield b' ∧ P (done ++ [a]) b') :
    P l (forIn l init f) := by
  suffices h : ∀ rest done b, l = done ++ rest → P done b → P l (forIn rest b f) from h l [] init rfl h0
  intro rest
  induction rest with
  | nil => intro done b hl hb; simp only [List.append_nil] at hl; subst hl; exact hb
  | cons a rest ih =>
    intro done b hl hb
    obtain ⟨b', hf, hb'⟩ := hs done a rest b hl hb
    rw [List.forIn_cons, hf]
    exact ih (done ++ [a]) b' (by rw [hl]; simp) hb'

/-- With distinct ids, the task at `j` is the one `taskIndex` finds by its id. -/
theorem taskIndex_nodup {l : List Task} (hnd : (l.map (·.id)).Nodup) {j : Nat} (hj : j < l.length) :
    (taskIndex l (l.getD j default).id).1 = j := by
  have hget : (l.map (·.id))[j]? = some (l.getD j default).id := by
    simp [List.getD_eq_getElem?_getD, hj]
  have hfirst : ∀ i < j, (l.map (·.id))[i]? ≠ some (l.getD j default).id := by
    intro i hi h
    have hi' : i < (l.map (·.id)).length := by simp; omega
    have hj' : j < (l.map (·.id)).length := by simp; omega
    rw [List.getElem?_eq_getElem hi'] at h
    have := (List.Nodup.getElem_inj hnd (i := i) (j := j) (hi := hi') (hj := hj')).mp
      (by rw [Option.some.inj h]; simp [List.getD_eq_getElem?_getD, hj])
    omega
  rw [taskIndex_eq, firstIndex_of_first hget hfirst]
  rfl

/-- A step of the type implementation that `stepAt` answers is a step of the line. -/
theorem mem_of_stepAt {t : Task} {p : Int64} (h : (stepAt t p).1.implements = true) : (stepAt t p).1 ∈ t.line := by
  unfold stepAt at h ⊢
  split at h
  · exact absurd h (by decide)
  · rename_i hp
    simp only [hp, Bool.false_eq_true, ↓reduceIte] at ⊢
    exact mem_of_getD_implements h

/-- The rows' contract on a state's tasks: their ids are distinct (`plan.FromBlocks` refuses a plan that
names one id twice, and `plan_tasks`' key is (issue, generation, task)); each step of the type
implementation is a step place (the adapter's `lineSteps` sets `Implements` only there); each line is
shorter than `2 ^ 62` steps, the proofs' bound on a place as an `Int64`; and no group of joined steps holds a step of
the type implementation (`JoinsApart`: plan intake refuses such a join, INFRA-3570). -/
def Contract (s : State) : Prop :=
  (s.tasks.map (·.id)).Nodup ∧ (∀ u ∈ s.tasks, ImplementsAtSteps u) ∧ (∀ u ∈ s.tasks, u.line.length < 2 ^ 62) ∧
    (∀ u ∈ s.tasks, JoinsApart u)

/-- `Y` is the input `X` returned: its id, its last implementing place, its count of returns raised by one,
and its line. -/
def Returned (X Y : Task) : Prop :=
  key Y = (X.id, lastImplementation X, X.pass + 1, X.line)

/-- An input `returnInputs` sends back: one the list names that is revocable (its steps passed, its work not on main
by its own pull request) and has an implementing place. -/
def Goes (ids : List String) (X : Task) : Prop :=
  X.id ∈ ids ∧ revocable X = true ∧ lastImplementation X ≠ 0

instance (ids : List String) (X : Task) : Decidable (Goes ids X) := by unfold Goes; infer_instance

theorem getD_mem {l : List Task} {j : Nat} (h : j < l.length) : l.getD j default ∈ l := by
  simp [List.getD_eq_getElem?_getD, h]

/-- An id of a task of `l` is found by `taskIndex`, at an index of a task with that id. -/
theorem taskIndex_mem {l : List Task} {id : String} (h : id ∈ l.map (·.id)) :
    (taskIndex l id).1 < l.length ∧ (l.getD (taskIndex l id).1 default).id = id := by
  cases hi : firstIndex id (l.map (·.id)) with
  | none => exact absurd h (firstIndex_none hi)
  | some k =>
    have hg := firstIndex_some_get hi
    have hk : (taskIndex l id).1 = k := by simp [taskIndex_eq, hi]
    rw [hk]
    simp only [List.getElem?_map, Option.map_eq_some_iff] at hg
    obtain ⟨u, hu, hid⟩ := hg
    have hlt : k < l.length := (List.getElem?_eq_some_iff.mp hu).1
    exact ⟨hlt, by simp [List.getD_eq_getElem?_getD, hu, hid]⟩

/-- Two lists of tasks whose every index holds the same id have the same ids. -/
theorem ids_of_getD {a b : List Task} (hl : a.length = b.length) (h : ∀ j < b.length, (a.getD j default).id = (b.getD j default).id) :
    a.map (·.id) = b.map (·.id) := by
  apply List.ext_getElem (by simp [hl])
  intro n h1 h2
  have hn : n < b.length := by simpa using h2
  have := h n hn
  simp [List.getD_eq_getElem?_getD, hn, show n < a.length by omega] at this
  simpa using this

/-- What `returnInputs` leaves, for distinct ids of tasks of the state: each task the list names that is revocable
stands returned, its start owed or held; every other task is as it was; no start is removed. -/
theorem returnInputs_spec (st : Stepping) (ids : List String) (base : FailedInput) (carried : Handoff)
    (hc : Contract st.s) (hids : ids.Nodup) (hin : ∀ id ∈ ids, id ∈ st.s.tasks.map (·.id)) :
    let out := returnInputs st ids base carried
    out.s.tasks.length = st.s.tasks.length ∧
    (∀ j < st.s.tasks.length,
      (Goes ids (st.s.tasks.getD j default) →
        Returned (st.s.tasks.getD j default) (out.s.tasks.getD j default) ∧
        starts (st.s.tasks.getD j default).id st < starts (st.s.tasks.getD j default).id out ∧
        InputEntered (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (¬ Goes ids (st.s.tasks.getD j default) → out.s.tasks.getD j default = st.s.tasks.getD j default)) ∧
    ∀ i, starts i st ≤ starts i out := by
  intro out
  obtain ⟨hnd, hsteps, hN, hJ⟩ := hc
  let P : List String → Stepping → Prop := fun done x =>
    x.s.tasks.length = st.s.tasks.length ∧
    (∀ j < st.s.tasks.length,
      (Goes done (st.s.tasks.getD j default) →
        Returned (st.s.tasks.getD j default) (x.s.tasks.getD j default) ∧
        starts (st.s.tasks.getD j default).id st < starts (st.s.tasks.getD j default).id x ∧
        InputEntered (st.s.tasks.getD j default) (x.s.tasks.getD j default)) ∧
      (¬ Goes done (st.s.tasks.getD j default) → x.s.tasks.getD j default = st.s.tasks.getD j default)) ∧
    ∀ i, starts i st ≤ starts i x
  have h0 : P [] st := ⟨rfl, fun j _ => ⟨fun h => absurd h.1 (by simp), fun _ => rfl⟩, fun _ => Nat.le_refl _⟩
  show P ids (returnInputs st ids base carried)
  unfold returnInputs
  simp only [Id.run_bind, id_run]
  refine forIn_prefix ids st _ P h0 ?_
  intro done a rest b hl hb
  obtain ⟨hblen, hbj, hbs⟩ := hb
  have hnot : a ∉ done := by
    rw [hl] at hids
    exact fun hm => (List.nodup_append.mp hids).2.2 a hm a (List.mem_cons_self) rfl
  obtain ⟨hj0, hX0⟩ := taskIndex_mem (hin a (by rw [hl]; simp))
  -- `b` holds the state's ids at every index
  have hbid : ∀ j < st.s.tasks.length, (b.s.tasks.getD j default).id = (st.s.tasks.getD j default).id := by
    intro j hj
    by_cases hg : Goes done (st.s.tasks.getD j default)
    · exact congrArg Prod.fst ((hbj j hj).1 hg).1
    · rw [(hbj j hj).2 hg]
  have hbids : b.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_of_getD hblen (fun j hj => hbid j (by omega))
  let j0 := (taskIndex st.s.tasks a).1
  let X0 := st.s.tasks.getD j0 default
  have hbj0 : (taskIndex b.s.tasks a).1 = j0 := by rw [taskIndex_of_ids a hbids]
  have hnotdone : ¬ Goes done X0 := fun h => hnot (hX0 ▸ h.1)
  have hbX0 : b.s.tasks.getD j0 default = X0 := (hbj j0 hj0).2 hnotdone
  -- a task of the state with id `a` stands at `j0`
  have hidx : ∀ j < st.s.tasks.length, (st.s.tasks.getD j default).id = a → j = j0 := by
    intro j hj he
    have := taskIndex_nodup hnd hj
    rw [he] at this
    exact this.symm
  have hgoes : ∀ j < st.s.tasks.length, j ≠ j0 →
      (Goes (done ++ [a]) (st.s.tasks.getD j default) ↔ Goes done (st.s.tasks.getD j default)) := by
    intro j hj hne
    unfold Goes
    constructor
    · rintro ⟨hm, h2, h3⟩
      rcases List.mem_append.mp hm with hm | hm
      · exact ⟨hm, h2, h3⟩
      · exact absurd (hidx j hj (List.mem_singleton.mp hm)) hne
    · rintro ⟨hm, h2, h3⟩
      exact ⟨List.mem_append_left _ hm, h2, h3⟩
  by_cases hc : ((!revocable X0) || lastImplementation X0 == 0) = true
  · refine ⟨b, ?_, ?_⟩
    · simp only [hbj0, hbX0, hc, ↓reduceIte]
      rfl
    · have hng : ¬ Goes (done ++ [a]) X0 := by
        rintro ⟨-, h2, h3⟩
        simp [h2, h3] at hc
      refine ⟨hblen, fun j hj => ?_, hbs⟩
      by_cases hj0' : j = j0
      · subst hj0'
        exact ⟨fun h => absurd h hng, fun _ => hbX0⟩
      · rw [hgoes j hj hj0']
        exact hbj j hj
  · have hc' : revocable X0 = true ∧ lastImplementation X0 ≠ 0 := by
      simpa using hc
    have hX0mem : X0 ∈ st.s.tasks := getD_mem hj0
    obtain ⟨hok, himp⟩ := (lastImplementation_spec X0 (hN X0 hX0mem)).1 hc'.2
    obtain ⟨ha, hr, hm⟩ := hsteps X0 hX0mem _ (mem_of_stepAt himp) himp
    refine ⟨returnInput b a (lastImplementation X0) { base with input := a, head := X0.passedHead } carried, ?_, ?_⟩
    · simp only [hbj0, hbX0, hc, Bool.false_eq_true, ↓reduceIte, hX0]
      rfl
    · obtain ⟨hlen', hothers, hkey, hst, hge, hent⟩ := returnInput_spec b a (lastImplementation X0)
        { base with input := a, head := X0.passedHead } carried j0 hbj0
        (by rw [hblen]; exact hj0) (by rw [hbX0]; exact hX0)
        (by rw [hbX0]; exact grouped_lastImplementation (hJ X0 hX0mem) (hN X0 hX0mem) hc'.2)
        (by rw [hbX0]; exact ha) (by rw [hbX0]; exact hr) (by rw [hbX0]; exact hm)
      rw [hbX0] at hkey hent
      refine ⟨hlen'.trans hblen, fun j hj => ?_, fun i => Nat.le_trans (hbs i) (hge i)⟩
      by_cases hj0' : j = j0
      · subst hj0'
        refine ⟨fun _ => ⟨hkey, ?_, hent⟩, fun h => absurd ⟨by rw [hX0]; simp, hc'.1, hc'.2⟩ h⟩
        rw [hX0]
        exact Nat.lt_of_le_of_lt (hbs a) hst
      · rw [hgoes j hj hj0', hothers j hj0']
        refine ⟨fun h => ⟨((hbj j hj).1 h).1, Nat.lt_of_lt_of_le ((hbj j hj).1 h).2.1 (hge _),
          ((hbj j hj).1 h).2.2⟩, (hbj j hj).2⟩

end Workflow.Rows
