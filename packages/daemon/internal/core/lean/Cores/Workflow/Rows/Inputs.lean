import Cores.Workflow.Rows.StartsExact
import Cores.Workflow.Rows.EnterFields
import Cores.Workflow.Rows.LastImpl

/-!
# What a return of an input writes

`returnInput` (`Step.lean`) sends one input back to its last implementing place; `returnInputs` does
so for each input of a list that may go back. `returnInput_spec` says what one return leaves: the
input stands at the place, its count of returns raised and its rounds counted where asked, no other
task changed, no defect recorded, and the input's start owed or held. `returnInputs_spec` lifts that
over the list, for a state whose task ids are distinct.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-- A step of the type implementation is a step place: never the acceptance, the retro or the merge.
The adapter sets `Implements` only on a step place (`corerun/workflowcore/line.go`, `lineSteps`). -/
def ImplementsAtSteps (u : Task) : Prop :=
  ∀ step ∈ u.line, step.implements = true →
    step.phase ≠ Accepting ∧ step.phase ≠ Retro ∧ step.phase ≠ Merging

/-- A loop that appends one effect of each element keeps a property every appended effect has. -/
theorem forIn_appends {α : Type} (l : List α) (init : List Effect) (g : α → Effect) (P : Effect → Prop)
    (h0 : ∀ e ∈ init, P e) (hg : ∀ a, P (g a)) :
    ∀ e ∈ Id.run (forIn (m := Id) l init (fun a r => pure (ForInStep.yield (r ++ [g a])))), P e :=
  forIn_inv l init _ (fun r => ∀ e ∈ r, P e) h0 (fun a b hb e he => by
    have he' : e ∈ b ++ [g a] := he
    rcases List.mem_append.mp he' with he | he
    · exact hb e he
    · rw [List.mem_singleton.mp he]; exact hg a)

theorem countRound_tells (s : State) (t : Task) (pr : PullRequest) (p : Int64) :
    ∀ e ∈ (countRound s t pr p).2, e.kind = EffectPost ∨ e.kind = EffectNotice ∨ e.kind = EffectTell := by
  unfold countRound
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  repeat' split
  all_goals intro e he
  all_goals simp only [List.mem_append, List.mem_singleton, List.nil_append, List.not_mem_nil, false_or] at he
  all_goals first
    | (rcases he with rfl | rfl <;> simp)
    | (subst he; simp)
    | exact forIn_appends _ _ _ (fun e => e.kind = EffectPost ∨ e.kind = EffectNotice ∨ e.kind = EffectTell)
        (fun e he => by
          simp only [List.mem_append, List.mem_singleton, List.nil_append] at he
          rcases he with rfl | rfl <;> simp)
        (fun a => by simp) e he

/-! ## One input -/

/-- `returnInput` from where it has the input it writes: it writes `input` at `id`'s index, enters it
moved back, marks its owed start failed by `why`, and emits the round's `tells`. -/
def inputTail (st : Stepping) (id : String) (input : Task) (tells : List Effect) (why : FailedInput)
    (carried : Handoff) (reason : String) : Stepping := Id.run do
  let mut st := { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks id).1 input }
  let owed := st.effects.length
  st := enter st input true carried reason default
  st := { st with effects := oweFailedFrom st.effects owed id why }
  for e in (st.effects.drop owed).reverse do
    if (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id then
      if e.kind == EffectAwaitAgent then st := setAgentWaitFailure st e.id why
      break
  for e in tells do
    st := (emit st e).2
  return st

theorem returnInput_eq (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (counts : Bool)
    (carried : Handoff) (reason : String) :
    returnInput st id place why counts carried reason =
      let X := st.s.tasks.getD (taskIndex st.s.tasks id).1 default
      let X1 := { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1, reruns := 0 }
      let ct := if counts = true then countRound st.s X1 (ownPull X1) X.«at» else (X1, [])
      inputTail st id ct.1 ct.2 why carried reason := by
  unfold returnInput inputTail
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  split <;> rfl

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
    (effects : List Effect) (from_ : Nat) (id : String) (why : FailedInput) :
    (oweFailedFrom effects from_ id why).countP p = effects.countP p := by
  unfold oweFailedFrom
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  split
  · rfl
  · exact countP_set_same p _ _ _ (hp _ why)

theorem isDefect_failed (e : Effect) (w : FailedInput) : isDefect { e with owe.failed := w } = isDefect e := rfl

theorem isStart_failed (i : String) (e : Effect) (w : FailedInput) :
    isStart i { e with owe.failed := w } = isStart i e := rfl

/-- The effects of a round's tells are posts, notices and tells: neither defects nor starts. -/
def Quiet (tells : List Effect) : Prop :=
  ∀ e ∈ tells, e.kind = EffectPost ∨ e.kind = EffectNotice ∨ e.kind = EffectTell

theorem quiet_defect {e : Effect} (h : e.kind = EffectPost ∨ e.kind = EffectNotice ∨ e.kind = EffectTell) :
    isDefect e = false := by
  rcases h with h | h | h <;> simp [isDefect, h, EffectPost, EffectNotice, EffectTell, EffectRecordDefect]

theorem quiet_start (i : String) {e : Effect} (h : e.kind = EffectPost ∨ e.kind = EffectNotice ∨ e.kind = EffectTell) :
    isStart i e = false := by
  rcases h with h | h | h <;>
    simp [isStart, h, EffectPost, EffectNotice, EffectTell, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]

/-- The emits of quiet tells keep the tasks and every count of defects or starts. -/
theorem emitTells (p : Effect → Bool) (hp : ∀ e, (e.kind = EffectPost ∨ e.kind = EffectNotice ∨ e.kind = EffectTell) →
    p e = false) (tells : List Effect) (h : Quiet tells) (x : Stepping) :
    let y := Id.run (forIn tells x fun e r => pure (ForInStep.yield (emit r e).2))
    y.s.tasks = x.s.tasks ∧ count p y = count p x := by
  intro y
  refine forIn_inv_mem (β := Stepping) tells x _ (fun r => r.s.tasks = x.s.tasks ∧ count p r = count p x) ⟨rfl, rfl⟩ ?_
  intro e he r hr
  refine ⟨hr.1, ?_⟩
  show count p (emit r e).2 = count p x
  rw [count_emit, hp { e with id := r.s.lastEffect + 1 } (h e he), hr.2]
  simp

theorem rerunTells_quiet (s : State) (t : Task) (again : Bool) : Quiet (rerunTells s t again).2 := by
  unfold rerunTells
  dsimp only
  repeat' split
  all_goals
    intro e he
    simp only [List.mem_cons, List.not_mem_nil, or_false] at he
    try (subst he; exact Or.inr (Or.inl rfl))

theorem isStart_fresh (i : String) (e : Effect) : isStart i { e with owe.fresh := true } = isStart i e := rfl

theorem isDefect_fresh (e : Effect) : isDefect { e with owe.fresh := true } = isDefect e := rfl

/-- Marking a start fresh keeps every count of effects that does not read `owe.fresh`. -/
theorem count_markFresh (p : Effect → Bool) (hp : ∀ e : Effect, p { e with owe.fresh := true } = p e)
    (st : Stepping) (owed : Nat) (id : String) : count p (markFresh st owed id) = count p st := by
  obtain ⟨ws, cw, h⟩ := markFresh_eq st owed id
  rw [h]
  exact countP_oweFreshFrom p hp _ _ _

/-- What a return writes after its entry keeps the tasks and every count of effects that reads neither
`owe.fresh` nor a quiet effect. -/
theorem rerunTail_spec (p : Effect → Bool)
    (hq : ∀ e, (e.kind = EffectPost ∨ e.kind = EffectNotice ∨ e.kind = EffectTell) → p e = false)
    (hp : ∀ e : Effect, p { e with owe.fresh := true } = p e) (E : Stepping) (owed : Nat) (id : String) (t : Task)
    (again : Bool) (tells : List Effect) (h : Quiet tells) :
    (rerunTail E owed id t again tells).s.tasks = E.s.tasks ∧ count p (rerunTail E owed id t again tells) = count p E := by
  have hQ : Quiet (tells ++ (rerunTells E.s t again).2) := fun e he => by
    rcases List.mem_append.mp he with he | he
    · exact h e he
    · exact rerunTells_quiet E.s t again e he
  refine ⟨rerunTail_tasks _ _ _ _ _ _, ?_⟩
  unfold rerunTail tellsLoop
  rw [(emitTells p hq _ hQ _).2]
  split
  · exact count_markFresh p hp E owed id
  · rfl

/-- What one input's tail leaves: only the input's index written, its key the one it was written with,
no defect recorded, the input's start owed or held, and no task's start removed. -/
theorem inputTail_spec (st : Stepping) (id : String) (input : Task) (tells : List Effect) (why : FailedInput)
    (carried : Handoff) (reason : String) (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id) (hin : input.id = id)
    (ha : (stepAt input input.«at»).1.phase ≠ Accepting) (hr : (stepAt input input.«at»).1.phase ≠ Retro)
    (hm : (stepAt input input.«at»).1.phase ≠ Merging) (htells : Quiet tells) :
    let out := inputTail st id input tells why carried reason
    Frame k (putTask st.s.tasks k input) out.s.tasks ∧ key (out.s.tasks.getD k default) = key input ∧
      defects out = defects st ∧ starts id st < starts id out ∧ (∀ i, starts i st ≤ starts i out) ∧
      Entered input (out.s.tasks.getD k default) := by
  intro out
  let st1 : Stepping := { st with s.tasks := putTask st.s.tasks k input }
  have hids : st1.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_put (by rw [hid, hin])
  have hidx : (taskIndex st1.s.tasks input.id).1 = k := by rw [taskIndex_of_ids _ hids, hin, hkk]
  have hget : st1.s.tasks.getD k default = input := by
    show (putTask st.s.tasks k input).getD k default = input
    simp [putTask, List.getD_eq_getElem?_getD, hk]
  have hkey : key input = key (st1.s.tasks.getD (taskIndex st1.s.tasks input.id).1 default) := by rw [hidx, hget]
  have hframe := enter_frame st1 input true carried reason default hkey
  rw [hidx] at hframe
  have hdef := defects_enter st1 input true carried reason default
  have hst := enter_starts st1 input true carried reason default hkey ha hr hm
  have hge := fun i => starts_enter_ge i st1 input true carried reason default
  have hent := enter_fields st1 input true carried reason default k hidx
    (by show k < (putTask st.s.tasks k input).length; simp [putTask, hk]) hget hr hm
  rw [hin] at hst
  let st2 := enter st1 input true carried reason default
  let st3 : Stepping := { st2 with effects := oweFailedFrom st2.effects st1.effects.length id why }
  have h3d : defects st3 = defects st2 := countP_oweFailedFrom isDefect isDefect_failed _ _ _ _
  have h3s : ∀ i, starts i st3 = starts i st2 := fun i => countP_oweFailedFrom (isStart i) (isStart_failed i) _ _ _ _
  -- the search for the input's owed start writes no task and no effect
  have hloop : ∀ (l : List Effect),
      let y := Id.run (forIn l st3 fun e r =>
        if ((e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id) = true then
          if (e.kind == EffectAwaitAgent) = true then pure (ForInStep.done (setAgentWaitFailure r e.id why))
          else pure (ForInStep.done r)
        else pure (ForInStep.yield r))
      y.s.tasks = st3.s.tasks ∧ y.effects = st3.effects := by
    intro l
    refine forIn_inv (β := Stepping) l st3 _ (fun r => r.s.tasks = st3.s.tasks ∧ r.effects = st3.effects) ⟨rfl, rfl⟩ ?_
    intro e r hr
    split
    · split
      · exact ⟨(setAgentWaitFailure_tasks r e.id why).1.trans hr.1, (setAgentWaitFailure_tasks r e.id why).2.trans hr.2⟩
      · exact hr
    · exact hr
  have hS : ∀ (L : List Effect) (f : Effect → Stepping → Id (ForInStep Stepping)),
      (∀ e r, (ForInStep.val (f e r)).s.tasks = r.s.tasks ∧ (ForInStep.val (f e r)).effects = r.effects) →
      (Id.run (forIn L st3 f)).s.tasks = st3.s.tasks ∧ (Id.run (forIn L st3 f)).effects = st3.effects := by
    intro L f hf
    exact forIn_inv (β := Stepping) L st3 f (fun r => r.s.tasks = st3.s.tasks ∧ r.effects = st3.effects) ⟨rfl, rfl⟩
      (fun e r hr => ⟨(hf e r).1.trans hr.1, (hf e r).2.trans hr.2⟩)
  have hT := fun x => emitTells isDefect (fun e h => quiet_defect h) tells htells x
  have hTs := fun i x => emitTells (isStart i) (fun e h => quiet_start i h) tells htells x
  let L := (st3.effects.drop st1.effects.length).reverse
  let f : Effect → Stepping → Id (ForInStep Stepping) := fun e r =>
    if ((e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id) = true then
      if (e.kind == EffectAwaitAgent) = true then pure (ForInStep.done (setAgentWaitFailure r e.id why))
      else pure (ForInStep.done r)
    else pure (ForInStep.yield r)
  have hout : out = Id.run (forIn tells (Id.run (forIn L st3 f)) fun e r => pure (ForInStep.yield (emit r e).2)) := by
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
  have hXd : defects X = defects st3 := by show X.effects.countP isDefect = st3.effects.countP isDefect; rw [hXe]
  have hXs : ∀ i, starts i X = starts i st3 := fun i => by
    show X.effects.countP (isStart i) = st3.effects.countP (isStart i); rw [hXe]
  obtain ⟨hTt, hTd⟩ := hT X
  have hTs' := fun i => (hTs i X).2
  simp only [defects, starts] at hTd hTs' hXd hXs h3d h3s hdef hst hge ⊢
  have h1 : count isDefect st1 = count isDefect st := rfl
  have h1s : ∀ i, count (isStart i) st1 = count (isStart i) st := fun _ => rfl
  have h3t : st3.s.tasks = st2.s.tasks := rfl
  refine ⟨?_, ?_, ?_, ?_, fun i => ?_, ?_⟩
  · rw [hTt, hXt, h3t]; exact hframe
  · rw [hTt, hXt, h3t, hframe.key_eq k, hget]
  · rw [hTd, hXd, h3d, hdef, h1]
  · rw [hTs', hXs, h3s, ← h1s]; exact hst
  · rw [hTs', hXs, h3s, ← h1s]; exact hge i
  · rw [hTt, hXt, h3t]; exact hent

theorem stepAt_congr {a b : Task} (hl : a.line = b.line) (p : Int64) : stepAt a p = stepAt b p := by
  unfold stepAt; rw [hl]

theorem countRound_keeps (s : State) (t : Task) (pr : PullRequest) (p : Int64) :
    (countRound s t pr p).1.passedHead = t.passedHead ∧ (countRound s t pr p).1.state = t.state ∧
      (countRound s t pr p).1.wait = t.wait := by
  unfold countRound
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  repeat' split
  all_goals exact ⟨rfl, rfl, rfl⟩

/-- `u` is the returned input `X` as its entry leaves it: running or waiting on its children, with no wait or
the agent's wait, its passed head kept. -/
def InputEntered (X u : Task) : Prop :=
  u.passedHead = X.passedHead ∧ (u.state = TaskRunning ∨ u.state = TaskAwaitingChildren) ∧
    (u.wait = "" ∨ u.wait = WaitAgent)

/-- One input's return: only its index written, there at `place` with its count of returns raised and a
round counted where `counts`, on its line; no defect recorded; its start owed or held; no start removed. -/
theorem returnInput_spec (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (counts : Bool)
    (carried : Handoff) (reason : String) (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id)
    (ha : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Accepting)
    (hr : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Retro)
    (hm : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Merging) :
    let out := returnInput st id place why counts carried reason
    let X := st.s.tasks.getD k default
    out.s.tasks.length = st.s.tasks.length ∧
      (∀ j, j ≠ k → out.s.tasks.getD j default = st.s.tasks.getD j default) ∧
      key (out.s.tasks.getD k default) = (X.id, place, X.pass + 1, X.rounds + (if counts then 1 else 0), X.line) ∧
      defects out = defects st ∧ starts id st < starts id out ∧ (∀ i, starts i st ≤ starts i out) ∧
      InputEntered X (out.s.tasks.getD k default) := by
  intro out X
  have heq := returnInput_eq st id place why counts carried reason
  rw [hkk] at heq
  let X1 : Task := { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1, reruns := 0 }
  let ct := if counts = true then countRound st.s X1 (ownPull X1) X.«at» else (X1, [])
  have hct : ct.1.id = X.id ∧ ct.1.«at» = place ∧ ct.1.pass = X.pass + 1 ∧
      ct.1.rounds = X.rounds + (if counts then 1 else 0) ∧ ct.1.line = X.line ∧ Quiet ct.2 ∧
      ct.1.passedHead = X.passedHead ∧ ct.1.state = TaskRunning ∧ ct.1.wait = "" := by
    by_cases hc : counts = true
    · have hk := countRound_key st.s X1 (ownPull X1) X.«at»
      have hq := countRound_tells st.s X1 (ownPull X1) X.«at»
      have hkp := countRound_keeps st.s X1 (ownPull X1) X.«at»
      simp only [ct, hc, ↓reduceIte]
      exact ⟨hk.1, hk.2.1, hk.2.2.1, hk.2.2.2.1, hk.2.2.2.2, hq, hkp.1, hkp.2.1, hkp.2.2⟩
    · simp only [ct, hc, Bool.false_eq_true, ↓reduceIte]
      exact ⟨rfl, rfl, rfl, by simp [hc]; rfl, rfl, fun e he => by simp at he, rfl, rfl, rfl⟩
  have hout : out = inputTail st id ct.1 ct.2 why carried reason := heq
  have hs : stepAt ct.1 ct.1.«at» = stepAt X place := by rw [hct.2.1, stepAt_congr hct.2.2.2.2.1]
  obtain ⟨hfr, hkey, hdef, hst, hge, hent⟩ := inputTail_spec st id ct.1 ct.2 why carried reason k hkk hk hid
    (hct.1.trans hid) (by rw [hs]; exact ha) (by rw [hs]; exact hr) (by rw [hs]; exact hm) hct.2.2.2.2.2.1
  rw [← hout] at hfr hkey hdef hst hge hent
  have hph := hct.2.2.2.2.2.2.1
  have hsr := hct.2.2.2.2.2.2.2.1
  have hwr := hct.2.2.2.2.2.2.2.2
  refine ⟨?_, fun j hj => ?_, ?_, hdef, hst, hge, ?_⟩
  · rw [hfr.1]; simp [putTask]
  · rw [hfr.2.1 j hj]
    simp [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj)]
  · rw [hkey]
    simp only [key, hct.1, hct.2.1, hct.2.2.1, hct.2.2.2.1, hct.2.2.2.2.1]
  · obtain ⟨h1, h2, h3⟩ := hent
    refine ⟨h1.trans hph, ?_, ?_⟩
    · rcases h2 with h2 | h2
      · exact Or.inl (h2.trans hsr)
      · exact Or.inr h2
    · rcases h3 with h3 | h3
      · exact Or.inl (h3.trans hwr)
      · exact Or.inr h3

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
implementation is a step place (the adapter's `lineSteps` sets `Implements` only there); and each line is
shorter than `2 ^ 62` steps, the proofs' bound on a place as an `Int64`. -/
def Contract (s : State) : Prop :=
  (s.tasks.map (·.id)).Nodup ∧ (∀ u ∈ s.tasks, ImplementsAtSteps u) ∧ (∀ u ∈ s.tasks, u.line.length < 2 ^ 62)

/-- `Y` is the input `X` returned: its id, its last implementing place, its count of returns raised by one,
its rounds raised by one where the return counts, and its line. -/
def Returned (counts : Bool) (X Y : Task) : Prop :=
  key Y = (X.id, lastImplementation X, X.pass + 1, X.rounds + (if counts then 1 else 0), X.line)

/-- An input `returnInputs` sends back: one the list names that may go back and has an implementing place. -/
def Goes (ids : List String) (X : Task) : Prop :=
  X.id ∈ ids ∧ returnable X = true ∧ lastImplementation X ≠ 0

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

/-- What `returnInputs` leaves, for distinct ids of tasks of the state: each task the list names that may
go back stands returned, counted where the caller counts or it was done, its start owed or held; every
other task is as it was; no defect is recorded and no start removed. -/
theorem returnInputs_spec (st : Stepping) (ids : List String) (base : FailedInput) (round : Bool) (carried : Handoff)
    (reason : String) (hc : Contract st.s) (hids : ids.Nodup) (hin : ∀ id ∈ ids, id ∈ st.s.tasks.map (·.id)) :
    let out := returnInputs st ids base round carried reason
    out.s.tasks.length = st.s.tasks.length ∧
    (∀ j < st.s.tasks.length,
      (Goes ids (st.s.tasks.getD j default) →
        Returned (round || isDone (st.s.tasks.getD j default)) (st.s.tasks.getD j default) (out.s.tasks.getD j default) ∧
        starts (st.s.tasks.getD j default).id st < starts (st.s.tasks.getD j default).id out ∧
        InputEntered (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (¬ Goes ids (st.s.tasks.getD j default) → out.s.tasks.getD j default = st.s.tasks.getD j default)) ∧
    defects out = defects st ∧ ∀ i, starts i st ≤ starts i out := by
  intro out
  obtain ⟨hnd, hsteps, hN⟩ := hc
  let P : List String → Stepping → Prop := fun done x =>
    x.s.tasks.length = st.s.tasks.length ∧
    (∀ j < st.s.tasks.length,
      (Goes done (st.s.tasks.getD j default) →
        Returned (round || isDone (st.s.tasks.getD j default)) (st.s.tasks.getD j default) (x.s.tasks.getD j default) ∧
        starts (st.s.tasks.getD j default).id st < starts (st.s.tasks.getD j default).id x ∧
        InputEntered (st.s.tasks.getD j default) (x.s.tasks.getD j default)) ∧
      (¬ Goes done (st.s.tasks.getD j default) → x.s.tasks.getD j default = st.s.tasks.getD j default)) ∧
    defects x = defects st ∧ ∀ i, starts i st ≤ starts i x
  have h0 : P [] st := ⟨rfl, fun j _ => ⟨fun h => absurd h.1 (by simp), fun _ => rfl⟩, rfl, fun _ => Nat.le_refl _⟩
  show P ids (returnInputs st ids base round carried reason)
  unfold returnInputs
  simp only [Id.run_bind, id_run]
  refine forIn_prefix ids st _ P h0 ?_
  intro done a rest b hl hb
  obtain ⟨hblen, hbj, hbd, hbs⟩ := hb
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
  by_cases hc : (!returnable X0 || lastImplementation X0 == 0) = true
  · refine ⟨b, ?_, ?_⟩
    · simp only [hbj0, hbX0, hc, ↓reduceIte]
      rfl
    · have hng : ¬ Goes (done ++ [a]) X0 := by
        rintro ⟨-, h2, h3⟩
        simp [h2, h3] at hc
      refine ⟨hblen, fun j hj => ?_, hbd, hbs⟩
      by_cases hj0' : j = j0
      · subst hj0'
        exact ⟨fun h => absurd h hng, fun _ => hbX0⟩
      · rw [hgoes j hj hj0']
        exact hbj j hj
  · have hc' : returnable X0 = true ∧ lastImplementation X0 ≠ 0 := by
      simp only [Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, not_or, Bool.not_eq_false] at hc
      exact hc
    have hX0mem : X0 ∈ st.s.tasks := getD_mem hj0
    obtain ⟨hok, himp⟩ := (lastImplementation_spec X0 (hN X0 hX0mem)).1 hc'.2
    obtain ⟨ha, hr, hm⟩ := hsteps X0 hX0mem _ (mem_of_stepAt himp) himp
    refine ⟨returnInput b a (lastImplementation X0)
      { base with input := a, head := X0.passedHead } (round || isDone X0) carried reason, ?_, ?_⟩
    · simp only [hbj0, hbX0, hc, Bool.false_eq_true, ↓reduceIte, hX0]
      rfl
    · obtain ⟨hlen', hothers, hkey, hdef, hst, hge, hent⟩ := returnInput_spec b a (lastImplementation X0)
        { base with input := a, head := X0.passedHead } (round || isDone X0) carried reason j0 hbj0
        (by rw [hblen]; exact hj0) (by rw [hbX0]; exact hX0) (by rw [hbX0]; exact ha) (by rw [hbX0]; exact hr)
        (by rw [hbX0]; exact hm)
      rw [hbX0] at hkey hent
      refine ⟨hlen'.trans hblen, fun j hj => ?_, hdef.trans hbd, fun i => Nat.le_trans (hbs i) (hge i)⟩
      by_cases hj0' : j = j0
      · subst hj0'
        refine ⟨fun _ => ⟨hkey, ?_, hent⟩, fun h => absurd ⟨by rw [hX0]; simp, hc'.1, hc'.2⟩ h⟩
        rw [hX0]
        exact Nat.lt_of_le_of_lt (hbs a) hst
      · rw [hgoes j hj hj0', hothers j hj0']
        refine ⟨fun h => ⟨((hbj j hj).1 h).1, Nat.lt_of_lt_of_le ((hbj j hj).1 h).2.1 (hge _),
          ((hbj j hj).1 h).2.2⟩, (hbj j hj).2⟩

end Workflow.Rows
