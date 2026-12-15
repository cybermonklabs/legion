import Cores.Workflow.Rows.Frame

/-!
# The return of a failed step, read from the copy

`returnWork` (`step.go`), past its defect and its return of attested inputs, puts the task at the
place `returnPlace` answers, counts a round where it should, counts the run again where the place is
the one it failed at, enters that place, marks the start fresh where `rerunTells` says (design row 4),
emits the round's and the rerun's tells and ends the failed run. `returnWork_eq` writes that part as
`tailOf`, and `tailOf_spec` says what it leaves: the task at its index keeps its place, counts and line
as written, and the last effect is the run's `end_step`.

`returnTarget_spec` reads `returnTarget` (`Stepping.lean`) as the rule's words: the first step place
before the task's of the type implementation, by `ImplBefore`, else 0.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-! ## The steps of the type implementation before a task's place -/

/-- Step `j` of `t`'s line (from 0; its place is `j + 1`) stands before `t`'s place and is of the type
implementation: neither the retro nor the merge. -/
def ImplBefore (t : Task) (j : Nat) : Prop :=
  j < t.line.length ∧ (j : Int) + 1 < t.«at».toInt ∧ (t.line.getD j default).implements = true ∧
    (t.line.getD j default).phase ≠ Retro ∧ (t.line.getD j default).phase ≠ Merging

/-- `returnTarget`'s loop from place `p`, over the steps `l` from there on: the first place before
`t`'s whose step is of the type implementation and is a step place. -/
def firstImpl (t : Task) : List LineStep → Int64 → Option Int64
  | [], _ => none
  | step :: rest, p =>
    if (!decide (p < t.«at»)) = true then none
    else if (step.implements && isStepPlace t p) = true then some p
    else firstImpl t rest (p + 1)

/-- One pass of `returnTarget`'s loop, as Lean compiles it. -/
def targetBody (t : Task) (step : LineStep) (s : Option Int64 × Int64) : Id (ForInStep (Option Int64 × Int64)) :=
  if (!decide (s.2 < t.«at»)) = true then pure (ForInStep.done (none, s.2))
  else if (step.implements && isStepPlace t s.2) = true then pure (ForInStep.done (some s.2, s.2))
  else pure (ForInStep.yield (none, s.2 + 1))

theorem targetLoop (t : Task) : ∀ (l : List LineStep) (p : Int64),
    (forIn l ((none : Option Int64), p) (targetBody t) : Id (Option Int64 × Int64)).1 = firstImpl t l p
  | [], _ => rfl
  | step :: rest, p => by
    rw [List.forIn_cons]
    by_cases h1 : (!decide (p < t.«at»)) = true
    · simp only [targetBody, firstImpl, h1, ↓reduceIte]
      rfl
    · by_cases h2 : (step.implements && isStepPlace t p) = true
      · simp only [targetBody, firstImpl, h1, h2, ↓reduceIte, Bool.false_eq_true]
        rfl
      · simp only [targetBody, firstImpl, h1, h2, ↓reduceIte, Bool.false_eq_true]
        exact targetLoop t rest (p + 1)

theorem returnTarget_eq (t : Task) : returnTarget t = (firstImpl t t.line 1).getD 0 := by
  have e : ∀ f, f = targetBody t →
      (forIn t.line ((none : Option Int64), (1 : Int64)) f : Id (Option Int64 × Int64)).run.1 = firstImpl t t.line 1 := by
    rintro f rfl
    exact targetLoop t t.line 1
  unfold returnTarget
  simp only [Id.run_bind]
  rw [e]
  · cases firstImpl t t.line 1 <;> rfl
  · rfl

/-! ## Places as numbers -/

theorem ofNat_toInt {k : Nat} (h : k < 2 ^ 63) : (Int64.ofNat k).toInt = (k : Int) := by
  rw [Int64.toInt_ofNat_of_lt h]

theorem ofNat_succ (k : Nat) : Int64.ofNat (k + 1) + 1 = Int64.ofNat (k + 1 + 1) := by
  rw [Int64.ofNat_add (k + 1) 1]
  rfl

theorem ofNat_succ_sub (k : Nat) : Int64.ofNat (k + 1) - 1 = Int64.ofNat k := by
  rw [Int64.ofNat_add]
  simp

theorem ofNat_ne_zero {k : Nat} (h : k + 1 < 2 ^ 63) : Int64.ofNat (k + 1) ≠ 0 := by
  intro h0
  have := congrArg Int64.toInt h0
  rw [ofNat_toInt h] at this
  simp at this
  omega

/-- Place `j + 1` of a line of fewer than `2 ^ 62` steps is step `j`. -/
theorem stepAt_place (t : Task) {j : Nat} (hj : j < t.line.length) (hN : t.line.length < 2 ^ 62) :
    stepAt t (Int64.ofNat (j + 1)) = (t.line.getD j default, true) := by
  unfold stepAt
  have h1 : ¬ Int64.ofNat (j + 1) < 1 := by
    rw [Int64.lt_iff_toInt_lt, ofNat_toInt (by omega), Int64.toInt_one]
    omega
  have h2 : ¬ Int64.ofNat (j + 1) > Int64.ofNat t.line.length := by
    show ¬ Int64.ofNat t.line.length < Int64.ofNat (j + 1)
    rw [Int64.lt_iff_toInt_lt, ofNat_toInt (by omega), ofNat_toInt (by omega)]
    omega
  simp only [h1, h2, decide_false, Bool.or_false, Bool.false_eq_true, ↓reduceIte, ofNat_succ_sub,
    Int64.toNatClampNeg_ofNat_of_lt (show j < 2 ^ 63 by omega)]

/-- An element `getD` reads whose flag is set is an element of the list. -/
theorem mem_of_getD_implements {l : List LineStep} {i : Nat} (h : (l.getD i default).implements = true) :
    l.getD i default ∈ l := by
  rw [List.getD_eq_getElem?_getD] at h ⊢
  cases hi : l[i]? with
  | none => rw [hi] at h; exact absurd h (by decide)
  | some x => simpa using List.mem_of_getElem? hi

/-- A task whose step at its own place is of the type implementation implements. -/
theorem implements_of_stepAt {t : Task} (h : (stepAt t t.«at»).1.implements = true) : implements t = true := by
  unfold implements
  rw [List.any_eq_true]
  unfold stepAt at h
  split at h
  · exact absurd h (by decide)
  · exact ⟨_, mem_of_getD_implements h, h⟩

/-- A step place of a task stands at place 1 or later. -/
theorem at_ne_zero_of_stepAt {t : Task} (h : (stepAt t t.«at»).2 = true) : t.«at» ≠ 0 := by
  intro h0
  unfold stepAt at h
  rw [h0] at h
  simp at h

/-- What `firstImpl` finds from step `k` on, read as the rule: the first `ImplBefore` from `k` on,
or none where no step from `k` on is one. -/
theorem firstImpl_spec (t : Task) (hN : t.line.length < 2 ^ 62) : ∀ m k, t.line.length - k = m →
    (∀ q, firstImpl t (t.line.drop k) (Int64.ofNat (k + 1)) = some q →
      ∃ j, k ≤ j ∧ q = Int64.ofNat (j + 1) ∧ ImplBefore t j ∧ ∀ i, k ≤ i → i < j → ¬ ImplBefore t i) ∧
    (firstImpl t (t.line.drop k) (Int64.ofNat (k + 1)) = none → ∀ j, k ≤ j → ¬ ImplBefore t j)
  | m, k, hm => by
    by_cases hk : k < t.line.length
    · have hdrop : t.line.drop k = t.line.getD k default :: t.line.drop (k + 1) := by
        rw [List.drop_eq_getElem_cons hk]
        simp [List.getD_eq_getElem?_getD, hk]
      rw [hdrop]
      have hp : (Int64.ofNat (k + 1)).toInt = (k : Int) + 1 := by rw [ofNat_toInt (by omega)]; push_cast; rfl
      have hstep := stepAt_place t hk hN
      by_cases hP : Int64.ofNat (k + 1) < t.«at»
      · have hlt : (k : Int) + 1 < t.«at».toInt := by
          rw [Int64.lt_iff_toInt_lt, hp] at hP
          exact hP
        by_cases h2 : ((t.line.getD k default).implements && isStepPlace t (Int64.ofNat (k + 1))) = true
        · have hk' : ImplBefore t k := by
            simp only [Bool.and_eq_true, isStepPlace, hstep, Bool.true_and, bne_iff_ne, ne_eq] at h2
            exact ⟨hk, hlt, h2.1, h2.2.1, h2.2.2⟩
          have hf : firstImpl t (t.line.getD k default :: t.line.drop (k + 1)) (Int64.ofNat (k + 1)) =
              some (Int64.ofNat (k + 1)) := by
            simp only [firstImpl, hP, decide_true, Bool.not_true, Bool.false_eq_true, ↓reduceIte, h2]
          rw [hf]
          refine ⟨fun q hq => ?_, fun hn => by cases hn⟩
          cases hq
          exact ⟨k, Nat.le_refl k, rfl, hk', fun i hi hij => absurd hij (by omega)⟩
        · have hk' : ¬ ImplBefore t k := by
            intro hb
            apply h2
            simp only [Bool.and_eq_true, isStepPlace, hstep, Bool.true_and, bne_iff_ne, ne_eq]
            exact ⟨hb.2.2.1, hb.2.2.2.1, hb.2.2.2.2⟩
          have hf : firstImpl t (t.line.getD k default :: t.line.drop (k + 1)) (Int64.ofNat (k + 1)) =
              firstImpl t (t.line.drop (k + 1)) (Int64.ofNat (k + 1 + 1)) := by
            simp only [firstImpl, hP, decide_true, Bool.not_true, Bool.false_eq_true, ↓reduceIte, h2]
            rw [ofNat_succ]
          rw [hf]
          obtain ⟨ih1, ih2⟩ := firstImpl_spec t hN (m - 1) (k + 1) (by omega)
          refine ⟨fun q hq => ?_, fun hn j hj => ?_⟩
          · obtain ⟨j, hj, hq, hjb, hfirst⟩ := ih1 q hq
            refine ⟨j, by omega, hq, hjb, fun i hi hij => ?_⟩
            by_cases hik : i = k
            · subst hik; exact hk'
            · exact hfirst i (by omega) hij
          · by_cases hjk : j = k
            · subst hjk; exact hk'
            · exact ih2 hn j (by omega)
      · have hf : firstImpl t (t.line.getD k default :: t.line.drop (k + 1)) (Int64.ofNat (k + 1)) = none := by
          simp only [firstImpl, hP, decide_false, Bool.not_false, ↓reduceIte]
        rw [hf]
        refine ⟨fun q hq => (by cases hq), fun _ j hj hb => ?_⟩
        have hjb := hb.2.1
        apply hP
        rw [Int64.lt_iff_toInt_lt, hp]
        omega
    · have : t.line.drop k = [] := List.drop_eq_nil_of_le (by omega)
      rw [this]
      refine ⟨fun q hq => (by simp [firstImpl] at hq), fun _ j hj hb => ?_⟩
      have := hb.1
      omega

/-- `returnTarget` read as the rule: the first step before the task's place of the type
implementation, where one stands there, and 0 where none does. -/
theorem returnTarget_spec (t : Task) (hN : t.line.length < 2 ^ 62) :
    ((∃ j, ImplBefore t j) →
      ∃ j, returnTarget t = Int64.ofNat (j + 1) ∧ ImplBefore t j ∧ ∀ i < j, ¬ ImplBefore t i) ∧
    ((¬ ∃ j, ImplBefore t j) → returnTarget t = 0) := by
  obtain ⟨h1, h2⟩ := firstImpl_spec t hN _ 0 rfl
  simp only [List.drop_zero, Nat.zero_add] at h1 h2
  rw [returnTarget_eq]
  have hone : Int64.ofNat 1 = 1 := rfl
  rw [hone] at h1 h2
  cases hf : firstImpl t t.line 1 with
  | none =>
    refine ⟨fun ⟨j, hj⟩ => absurd hj (h2 hf j (Nat.zero_le j)), fun _ => rfl⟩
  | some q =>
    obtain ⟨j, -, hq, hjb, hfirst⟩ := h1 q hf
    exact ⟨fun _ => ⟨j, by simp [hq], hjb, fun i hij => hfirst i (Nat.zero_le i) hij⟩, fun h => absurd ⟨j, hjb⟩ h⟩

/-! ## The task a count of a round writes -/

theorem countRound_key (s : State) (t : Task) (pr : PullRequest) (p : Int64) :
    (countRound s t pr p).1.id = t.id ∧ (countRound s t pr p).1.«at» = t.«at» ∧
      (countRound s t pr p).1.pass = t.pass ∧ (countRound s t pr p).1.rounds = t.rounds + 1 ∧
      (countRound s t pr p).1.line = t.line := by
  unfold countRound
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  repeat' split
  all_goals exact ⟨rfl, rfl, rfl, rfl, rfl⟩

/-! ## The tail of a return -/

/-- Emits each of `tells`, in order. -/
def tellsLoop (tells : List Effect) (x : Stepping) : Stepping :=
  Id.run (forIn tells x fun e r => pure (ForInStep.yield (emit r e).2))

/-- `oweFreshFrom` on the effects of `st` from `owed` on: the last start of `id` there begins a new session,
and so does the agent wait, or the wait on open children, that holds it. -/
def markFresh (st : Stepping) (owed : Nat) (id : String) : Stepping :=
  let r := oweFreshFrom st.effects owed id
  let st1 : Stepping := { st with effects := r.1 }
  let st2 := match r.2.1 with
    | some episode => setAgentWaitFresh st1 episode
    | none => st1
  if r.2.2 = true then setChildrenWaitFresh st2 id else st2

/-- What a return writes once it entered `t` (`E`, from a stepping of `owed` effects): the start of `id`
marked fresh where `rerunTells` says, then the round's `tells` and the rerun's. -/
def rerunTail (E : Stepping) (owed : Nat) (id : String) (t : Task) (again : Bool) (tells : List Effect) :
    Stepping :=
  tellsLoop (tells ++ (rerunTells E.s t again).2)
    (if (rerunTells E.s t again).1 = true then markFresh E owed id else E)

/-- `returnWork` from where it has its place: it writes `t` at `ti`, enters it moved back, marks the rerun's
start fresh where it should, emits the round's `tells` and the rerun's, and ends the failed run as `worked`
says. -/
def tailOf (st : Stepping) (ti : Nat) (t : Task) (tells : List Effect) (again : Bool) (carried : Handoff)
    (reason : String) (ended : Notice) (worked : StepRecord) : Stepping :=
  (emit (rerunTail (enter { st with s.tasks := putTask st.s.tasks ti t } t true carried reason ended)
    st.effects.length t.id t again tells) { (default : Effect) with kind := EffectEndStep, step := worked }).2

/-- The tail of `returnWork` as the copy writes it, so that `returnWork_eq` compares like with like. -/
def tailCode (st : Stepping) (ti : Nat) (t : Task) (tells : List Effect) (again : Bool) (carried : Handoff)
    (reason : String) (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let mut st := { st with s.tasks := putTask st.s.tasks ti t }
  let owed := st.effects.length
  st := enter st t true carried reason ended
  let (fresh, rerunTold) := rerunTells st.s t again
  if fresh then
    let (effects, waited, held) := oweFreshFrom st.effects owed t.id
    st := { st with effects }
    if let some episode := waited then st := setAgentWaitFresh st episode
    if held then st := setChildrenWaitFresh st t.id
  for e in tells ++ rerunTold do
    st := (emit st e).2
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

theorem tailCode_eq (st : Stepping) (ti : Nat) (t : Task) (tells : List Effect) (again : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (worked : StepRecord) :
    tailCode st ti t tells again c reason ended worked = tailOf st ti t tells again c reason ended worked := by
  unfold tailCode tailOf rerunTail markFresh tellsLoop
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  generalize enter { st with s.tasks := putTask st.s.tasks ti t } t true c reason ended = E
  generalize rerunTells E.s t again = R
  obtain ⟨fresh, told⟩ := R
  cases fresh
  · rfl
  · generalize oweFreshFrom E.effects st.effects.length t.id = r
    obtain ⟨effects, waited, held⟩ := r
    cases waited <;> cases held <;> rfl

/-- `returnWork` past a defect and a return of inputs that do not apply, with a place to return to. -/
theorem returnWork_eq (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (round : Bool)
    (ended : Notice) (worked : StepRecord)
    (hdef : defectOf st.s (st.s.tasks.getD ti default) rt = ("", false))
    (hret : returnAttested st ti c round = (false, st))
    (hne : (returnPlace (st.s.tasks.getD ti default) rt).1 ≠ 0) :
    returnWork st ti rt c reason round ended worked =
      let T := st.s.tasks.getD ti default
      let P := returnPlace T rt
      let T2 := { T with wait := "", «at» := P.1, pass := T.pass + 1,
                         reruns := if (P.1 == T.«at») = true then T.reruns + 1 else 0 }
      let ct := if (round || P.2) = true then countRound st.s T2 st.s.pullRequest T.«at» else (T2, [])
      tailOf st ti ct.1 ct.2 (P.1 == T.«at») c reason ended
        { worked with result := ResultFailed, returnedTo := P.1 } := by
  have hne' : ((returnPlace (st.s.tasks.getD ti default) rt).1 == 0) = false := by simpa using hne
  simp only [← tailCode_eq]
  unfold returnWork tailCode
  simp only [Id.run_bind, hdef, hret, hne', id_pure, id_run, id_bind, Bool.false_eq_true, ↓reduceIte]
  split <;> rfl

theorem ids_put {a : List Task} {k : Nat} {u : Task} (h : (a.getD k default).id = u.id) :
    (putTask a k u).map (·.id) = a.map (·.id) := by
  unfold putTask
  rw [List.map_set]
  by_cases hk : k < a.length
  · apply List.ext_getElem (by simp)
    intro n h1 h2
    simp only [List.getElem_set, List.getElem_map]
    split
    · subst_vars
      simp [← h, List.getD_eq_getElem?_getD, hk]
    · rfl
  · simp only [List.length_map, Nat.not_lt] at hk ⊢
    exact List.set_eq_of_length_le (by simpa using hk)

theorem tellsLoop_tasks (tells : List Effect) (x : Stepping) : (tellsLoop tells x).s.tasks = x.s.tasks :=
  forIn_inv (β := Stepping) _ _ _ (fun p => p.s.tasks = x.s.tasks) rfl (fun _ _ hp => hp)

/-- `setAgentWaitFresh` writes only the agent waiters. -/
theorem setAgentWaitFresh_eq (st : Stepping) (ep : Core.EffectID) :
    ∃ ws, setAgentWaitFresh st ep = { st with s.agentWaiters := ws } := by
  unfold setAgentWaitFresh
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  split
  · rename_i r heq
    exact (forIn_inv (β := Option Stepping × Nat) _ _ _
      (fun q => ∀ r, q.1 = some r → ∃ ws, r = { st with s.agentWaiters := ws })
      (fun r h => by cases h)
      (fun w q _ r hr => by
        revert hr
        split
        · intro hr
          simp only [ForInStep.val, Option.some.injEq] at hr
          subst hr
          exact ⟨_, rfl⟩
        · intro hr
          simp [ForInStep.val] at hr)) r heq
  · exact ⟨st.s.agentWaiters, rfl⟩

/-- Marking a start fresh writes only the effects, the agent waiters and the wait on open children. -/
theorem markFresh_eq (st : Stepping) (owed : Nat) (id : String) :
    ∃ ws cw, markFresh st owed id =
      { st with effects := (oweFreshFrom st.effects owed id).1, s.agentWaiters := ws, s.childrenWait := cw } := by
  unfold markFresh
  generalize oweFreshFrom st.effects owed id = r
  obtain ⟨effects, waited, held⟩ := r
  have h2 : ∃ ws, (match waited with
      | some episode => setAgentWaitFresh { st with effects } episode
      | none => { st with effects } : Stepping) = { st with effects, s.agentWaiters := ws } := by
    cases waited with
    | none => exact ⟨st.s.agentWaiters, rfl⟩
    | some ep =>
      obtain ⟨ws, hws⟩ := setAgentWaitFresh_eq { st with effects } ep
      exact ⟨ws, hws⟩
  obtain ⟨ws, hws⟩ := h2
  dsimp only
  rw [hws]
  cases held
  · exact ⟨ws, st.s.childrenWait, rfl⟩
  · simp only [↓reduceIte]
    unfold setChildrenWaitFresh
    split
    · exact ⟨ws, { st.s.childrenWait with fresh := true }, rfl⟩
    · exact ⟨ws, st.s.childrenWait, rfl⟩

theorem markFresh_tasks (st : Stepping) (owed : Nat) (id : String) :
    (markFresh st owed id).s.tasks = st.s.tasks := by
  obtain ⟨ws, cw, h⟩ := markFresh_eq st owed id
  rw [h]

theorem rerunTail_tasks (E : Stepping) (owed : Nat) (id : String) (t : Task) (again : Bool) (tells : List Effect) :
    (rerunTail E owed id t again tells).s.tasks = E.s.tasks := by
  unfold rerunTail
  rw [tellsLoop_tasks]
  split
  · exact markFresh_tasks E owed id
  · rfl

/-- What `tailOf` leaves: the task at `ti` keeps the place, counts and line it was written with, and
the last effect is the run's `end_step`. -/
theorem tailOf_spec (st : Stepping) (ti : Nat) (t : Task) (tells : List Effect) (again : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (w : StepRecord) (hti : ti < st.s.tasks.length)
    (hid : (st.s.tasks.getD ti default).id = t.id) (hfirst : (taskIndex st.s.tasks t.id).1 = ti) :
    key ((tailOf st ti t tells again c reason ended w).s.tasks.getD ti default) = key t ∧
      ∃ i, (tailOf st ti t tells again c reason ended w).effects.getLast? =
        some { (default : Effect) with id := i, kind := EffectEndStep, step := w } := by
  let st1 : Stepping := { st with s.tasks := putTask st.s.tasks ti t }
  have hids : st1.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_put hid
  have hidx : (taskIndex st1.s.tasks t.id).1 = ti := by rw [taskIndex_of_ids t.id hids, hfirst]
  have hget : st1.s.tasks.getD ti default = t := by
    show (putTask st.s.tasks ti t).getD ti default = t
    simp [putTask, List.getD_eq_getElem?_getD, hti]
  have hframe := enter_frame st1 t true c reason ended (by rw [hidx, hget])
  rw [hidx] at hframe
  unfold tailOf
  generalize hl : rerunTail (enter st1 t true c reason ended) st.effects.length t.id t again tells = loop
  have htasks : loop.s.tasks = (enter st1 t true c reason ended).s.tasks := by
    rw [← hl]
    exact rerunTail_tasks _ _ _ _ _ _
  refine ⟨?_, loop.s.lastEffect + 1, ?_⟩
  · show key ((emit loop _).2.s.tasks.getD ti default) = key t
    rw [emit_tasks, htasks, hframe.key_eq ti, hget]
  · simp [emit]
