import Cores.Workflow.Rows.InputsOf
import Cores.Workflow.ProofsReturn
import Cores.Workflow.Rows.StartsExact

/-!
# R7's return, whole: every failed step of a task that implements returns as R7 says

`ReturnRule` states the return of a failed step of a task that implements, a fix or not:

- the work goes to the step the report names; otherwise to the last preceding implementation for
  an attesting step or the first for an ordinary step; if none precedes it, to the failed step itself;
  the count of returns rises by one;
- the destination's start is owed or held (one more start of the task among the effects);
- the phase-finished notice is told, or the owner is told that the task awaits its children;
- no other task changes, and the failed run ends failed, naming the destination.

`return_rule` proves it of the copy's `returnWork`.
-/

namespace Workflow.Rows.ReturnRule

open Workflow Workflow.Rows

set_option linter.unusedSimpArgs false

/-- A named return goes to its explicit destination. The default is the preferred preceding
implementation, or the failed step itself when none precedes it. -/
def ReturnsTo (t : Task) (rt dest : Int64) : Prop :=
  (0 < rt → dest = rt) ∧
  (¬ 0 < rt → (∃ j, ImplBefore t j) → ∃ j, dest = Int64.ofNat (j + 1) ∧ ImplBefore t j ∧
    ∀ i, PreferredImplementation (stepAt t t.«at»).1.attests i j → ¬ ImplBefore t i) ∧
  (¬ 0 < rt → (¬ ∃ j, ImplBefore t j) → dest = t.«at»)

/-- The step's last effect ends its run failed, returning to `dest`. -/
def EndsFailed (effects : List Effect) (dest : Int64) : Prop :=
  ∃ e, effects.getLast? = some e ∧ e.kind = EffectEndStep ∧ e.step.result = ResultFailed ∧ e.step.returnedTo = dest

/-- A function shaped as `returnWork`: the stepping, the failed task's index, the step the report names (0 none),
the report it carries, the move's reason, the phase-finished notice and the run's step record. -/
abbrev ReturnFn := Stepping → Nat → Int64 → Handoff → String → Notice → StepRecord → Stepping

/-- Place `p` of `T` is a working step: neither the acceptance, the retro nor the merge. -/
def Working (T : Task) (p : Int64) : Prop :=
  (stepAt T p).1.phase ≠ Accepting ∧ (stepAt T p).1.phase ≠ Retro ∧ (stepAt T p).1.phase ≠ Merging

/-- Once listed inputs are returned, a held reporter adds only its failed end, and only if it
entered the wait on this call. -/
def HeldSuffix (before pre out : Stepping) (ti : Nat) (worked : StepRecord) : Prop :=
  out = if (before.s.tasks.getD ti default).wait = WaitAttestation then pre
    else (emit pre { (default : Effect) with kind := EffectEndStep,
      step := { worked with result := ResultFailed } }).2

/-- R7, whole, for a failed step of a task that implements. -/
def ReturnRule (rw : ReturnFn) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (ended : Notice) (worked : StepRecord),
    ti < st.s.tasks.length → (taskIndex st.s.tasks (st.s.tasks.getD ti default).id).1 = ti →
    implements (st.s.tasks.getD ti default) = true →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    (st.s.tasks.getD ti default).line.length < 2 ^ 62 → ImplementsAtSteps (st.s.tasks.getD ti default) →
    Working (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» →
    (0 < rt → Working (st.s.tasks.getD ti default) rt) →
    let pre := returnAttested st ti c
    let out := rw st ti rt c reason ended worked
    let T' := out.s.tasks.getD ti default
    if pre.1 then
      let T := st.s.tasks.getD ti default
      T'.«at» = T.«at» ∧ T'.pass = T.pass ∧ T'.wait = WaitAttestation ∧
        starts T.id out = starts T.id st ∧ HeldSuffix st pre.2 out ti worked
    else
      let T := pre.2.s.tasks.getD ti default
      ReturnsTo T rt T'.«at» ∧ T'.pass = T.pass + 1 ∧ starts T.id pre.2 < starts T.id out ∧
        (∀ j, j ≠ ti → out.s.tasks.getD j default = pre.2.s.tasks.getD j default) ∧
        EndsFailed out.effects T'.«at» ∧
        (ended.kind ≠ "" → ∃ e ∈ out.effects, e.kind = EffectNotice ∧
          (e.notice = ended ∨ (e.notice.kind = NoticeAwaitingChildren ∧ e.notice.task = T.id)))

/-! ## Effects kept and added -/

theorem mem_emit_self (st : Stepping) (e : Effect) : { e with id := st.s.lastEffect + 1 } ∈ (emit st e).2.effects := by
  simp [emit]

theorem mem_emit_of_mem {st : Stepping} {x : Effect} (e : Effect) (h : x ∈ st.effects) : x ∈ (emit st e).2.effects := by
  simp [emit, h]

/-! ## The phase-finished notice -/

/-- The phase-finished notice `n`, or the owner's word that task `id` awaits its children. -/
def isTold (n : Notice) (id : String) (e : Effect) : Bool :=
  e.kind == EffectNotice && (e.notice == n || (e.notice.kind == NoticeAwaitingChildren && e.notice.task == id))

theorem moot_not_told (n : Notice) (id : String) : ∀ e : Effect, e.kind = EffectMoot → isTold n id e = false := by
  intro e h; simp [isTold, h, EffectMoot, EffectNotice]

macro "told_kinds" : tactic =>
  `(tactic| simp (config := { decide := true }) only [isTold, EffectNotice, EffectMoot, EffectOpen, EffectOweTask,
    EffectAwaitAgent, EffectAwaitChildren, EffectTakeMerge, EffectTellCloseHolds, EffectEndStep,
    EffectPost, EffectTell, String.reduceBEq, count_mk, beq_self_eq_true, Bool.or_true, Bool.true_or, Bool.and_true,
    Bool.or_false, Bool.false_or, Bool.and_false, Bool.false_and, Bool.true_and, Bool.false_eq_true, ↓reduceIte,
    Nat.add_zero, and_false, false_and, and_true, true_and, ite_self])

theorem told_waitAgent (n : Notice) (id : String) (st : Stepping) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) : count (isTold n id) st ≤ count (isTold n id) (waitAgent st t step start since) := by
  have := count_mootAgentTask (isTold n id) (moot_not_told n id) st t.id Core.EntrySuperseded
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, count, emit, List.countP_append, List.countP_singleton]
  simp only [count] at this
  omega

theorem told_takeMerge (n : Notice) (id : String) (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (hn : (n.kind != "") = true) : count (isTold n id) st < count (isTold n id) (takeMerge st t step claim n) := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_emit, count_mk, count_tellEnded,
    count_forget, hn]
  told_kinds
  omega

theorem count_ite_emit (p : Effect → Bool) {c : Prop} [Decidable c] (X : Stepping) (E : Effect) :
    count p (if c then (emit X E).2 else X) = count p X + (if c ∧ p { E with id := X.s.lastEffect + 1 } = true then 1 else 0) := by
  by_cases hc : c
  · simp only [hc, ↓reduceIte, true_and, count_emit]
  · simp only [hc, ↓reduceIte, false_and, Nat.add_zero]

theorem count_ite_emit_id (p : Effect → Bool) {c : Prop} [Decidable c] (X : Stepping) (E : Effect) :
    count p (@ite (Id Stepping) c _ (emit X E).2 X) =
      count p X + (if c ∧ p { E with id := X.s.lastEffect + 1 } = true then 1 else 0) :=
  count_ite_emit p X E

theorem count_ite_ge (p : Effect → Bool) {c : Prop} [Decidable c] (X Y : Stepping) (h : count p X ≤ count p Y) :
    count p X ≤ count p (if c then Y else X) := by
  by_cases hc : c
  · simp only [hc, ↓reduceIte]; exact h
  · simp only [hc, ↓reduceIte]; exact Nat.le_refl _

theorem count_ite_ge_id (p : Effect → Bool) {c : Prop} [Decidable c] (X Y : Stepping) (h : count p X ≤ count p Y) :
    count p X ≤ count p (@ite (Id Stepping) c _ Y X) := count_ite_ge p X Y h

set_option maxHeartbeats 2000000 in
theorem told_enterReady (n : Notice) (id : String) (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (mb : Bool) (c : Handoff) (reason : String) (fromAgent : Bool) (failed : FailedInput) (hn : (n.kind != "") = true) :
    count (isTold n id) st < count (isTold n id) (enterReady st t step claim mb c reason n fromAgent failed) := by
  have htm := fun x => told_takeMerge n id x t step claim hn
  have hmo := fun x m b => count_mootOwed (isTold n id) (moot_not_told n id) x m b
  have hma := fun x i b => count_mootAgentTask (isTold n id) (moot_not_told n id) x i b
  cases fromAgent
  all_goals
    unfold enterReady
    simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite_emit, count_ite_emit_id, count_ite,
      count_ite', count_emit, count_tellEnded, count_forget, count_remember, count_rememberHeld, hmo, hma, count_mk, hn,
      owe, Bool.not_false, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    told_kinds
    repeat' split
    all_goals first
      | omega
      | (refine Nat.lt_of_le_of_lt ?_ (htm _); simp only [hmo, hma, count_mk]; omega)
      | (first
          | refine Nat.lt_of_lt_of_le ?_ (count_ite_ge _ _ _ ?_)
          | refine Nat.lt_of_lt_of_le ?_ (count_ite_ge_id _ _ _ ?_)
         all_goals
           simp only [count_emit, count_tellEnded, count_remember, count_mk, hn, owe, hmo, hma]
           told_kinds
           omega)

theorem holdsStart_told (n : Notice) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) {reason : String}
    (hn : (n.kind != "") = true) :
    ((holdsStart st t mb c n reason).1 = true ∧
        count (isTold n t.id) st < count (isTold n t.id) (holdsStart st t mb c n reason).2) ∨
      ((holdsStart st t mb c n reason).1 = false ∧
        count (isTold n t.id) (holdsStart st t mb c n reason).2 = count (isTold n t.id) st) := by
  unfold holdsStart holdRetro awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  repeat' split
  all_goals
    first
      | (right; exact ⟨rfl, rfl⟩)
      | (left; refine ⟨rfl, ?_⟩
         simp only [count_ite, count_ite', count_emit, count_mk, count_tellEnded, hn]
         told_kinds
         first | omega | (split <;> omega))

set_option maxHeartbeats 2000000 in
/-- Entering `t` tells the phase-finished notice `n`, or that `t` awaits its children. -/
theorem told_enter (n : Notice) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (hn : (n.kind != "") = true) : count (isTold n t.id) st < count (isTold n t.id) (enter st t mb c reason n) := by
  have hs := holdsStart_told n (clearSignOff (forgetRunningAgent st t.id) t) t mb c (reason := reason) hn
  rw [show count (isTold n t.id) (clearSignOff (forgetRunningAgent st t.id) t) = count (isTold n t.id) st from
    count_enterFirst _ _ _] at hs
  have hw := fun x a b d e => told_waitAgent n t.id x a b d e
  have hr := fun a b c' d e f g h i => told_enterReady n t.id a b c' d e f g h i hn
  have hmo := fun x m b => count_mootOwed (isTold n t.id) (moot_not_told n t.id) x m b
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c n reason = p at hs ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at hs ⊢
  rcases hs with ⟨rfl, hc⟩ | ⟨rfl, hc⟩
  · simp only [↓reduceIte, count_rememberHeld]; exact hc
  · simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals
      first
        | (simp only [count_tellEnded, count_mk, hn]; told_kinds; omega)
        | (simp only [count_tellEnded, hn]; told_kinds
           apply Nat.lt_succ_of_le
           refine Nat.le_trans ?_ (hw _ _ _ _ _)
           simp only [hmo]
           try simp only [count_ite', count_mk]
           first | omega | (split <;> omega))
        | exact Nat.lt_of_le_of_lt (Nat.le_of_eq hc.symm) (hr _ _ _ _ _ _ _ _ _)

/-! ## The theorem -/

private def KeepsReporter (base out : Stepping) (ti : Nat) : Prop :=
  out.s.tasks.map (·.id) = base.s.tasks.map (·.id) ∧
    out.s.tasks.getD ti default = base.s.tasks.getD ti default ∧
    starts (base.s.tasks.getD ti default).id out = starts (base.s.tasks.getD ti default).id base

private theorem foreignIndex {st : Stepping} {ti : Nat} {id : String}
    (h : id ∈ st.s.tasks.map (·.id)) (hn : id ≠ (st.s.tasks.getD ti default).id) :
    let k := (taskIndex st.s.tasks id).1
    k < st.s.tasks.length ∧ (st.s.tasks.getD k default).id = id ∧ k ≠ ti := by
  obtain ⟨-, hk, hId⟩ := Workflow.taskIndex_found h
  exact ⟨hk, hId, fun e => hn (by rw [e] at hId; exact hId.symm)⟩

private theorem starts_after_nonstarts (i : String) (base out : Stepping) (l : List Effect)
    (he : out.effects = base.effects ++ l) (hn : ∀ e ∈ l, isStart i e = false) :
    starts i out = starts i base := by
  unfold starts count
  rw [he, List.countP_append, (List.countP_eq_zero (l := l)).2 (fun e hm => by rw [hn e hm]; decide),
    Nat.add_zero]

private theorem starts_returnInput_other (i : String) (st : Stepping) (id : String) (place : Int64)
    (why : FailedInput) (c : Handoff) (hm : id ∈ st.s.tasks.map (·.id)) (hne : id ≠ i) :
    starts i (returnInput st id place why c) = starts i st := by
  let k := (taskIndex st.s.tasks id).1
  let X := st.s.tasks.getD k default
  let moved := { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1,
    endedUnmerged := false }
  let left := leftFrom st X place
  have hl : left.s.tasks = st.s.tasks := leftFrom_tasks st X place
  let pre : Stepping := { left with s.tasks := putTask st.s.tasks k moved }
  let E := enter pre moved true c "" default
  obtain ⟨-, hk, hid⟩ := Workflow.taskIndex_found hm
  have hids : pre.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_put rfl
  have hidx : (taskIndex pre.s.tasks moved.id).1 = k := by
    rw [taskIndex_of_ids _ hids]
    change (taskIndex st.s.tasks (st.s.tasks.getD k default).id).1 = k
    rw [hid]
  have hget : pre.s.tasks.getD k default = moved := by
    simp [pre, putTask, List.getD_eq_getElem?_getD, hk, k]
  have hKey : key moved = key (pre.s.tasks.getD (taskIndex pre.s.tasks moved.id).1 default) := by
    rw [hidx, hget]
  have hd : moved.id ≠ i := hid.symm ▸ hne
  have hu : starts i E ≤ starts i pre := by
    simpa [one, hd, E] using starts_enter_le i pre moved true c "" default hKey
  have he : starts i E = starts i pre := Nat.le_antisymm hu (starts_enter_ge i pre moved true c "" default)
  calc
    starts i (returnInput st id place why c) = starts i E := by
      rw [returnInput_eq]
      change (inputTail left id moved why c).effects.countP (isStart i) = _
      rw [(inputTail_fields ..).2, countP_oweFailedFrom _ (isStart_failed i)]
      rw [show (taskIndex left.s.tasks id).1 = k by rw [hl]]
      rfl
    _ = starts i pre := he
    _ = starts i st := count_leftFrom _ (moot_not_start i) st X place

private theorem holdsForeign_keeps {base st : Stepping} {ti : Nat}
    (h : KeepsReporter base st ti) (ids : List String)
    (hValid : ∀ id ∈ ids, id ∈ base.s.tasks.map (·.id) ∧ id ≠ (base.s.tasks.getD ti default).id) :
    KeepsReporter base (holdInputs st ids) ti := by
  induction ids generalizing st with
  | nil => exact h
  | cons id ids ih =>
    refine ih ?_ (fun a ha => hValid a (.tail id ha))
    obtain ⟨hm, hn⟩ := hValid id List.mem_cons_self
    obtain ⟨-, -, hne⟩ := foreignIndex (h.1.symm ▸ hm) (h.2.1.symm ▸ hn)
    dsimp only [holdInputs]
    split
    · exact h
    · refine ⟨(waitVerifying_tasks _ _).2.1.trans h.1, ?_,
        by unfold starts count; rw [(waitVerifying_frame _ _).2.2.2]; exact h.2.2⟩
      rcases waitVerifying_cases st (taskIndex st.s.tasks id).1 with e | ⟨-, e⟩
      · rw [e]; exact h.2.1
      · rw [e, putTask_getD_ne (Ne.symm hne)]
        exact h.2.1

private theorem returnsForeign_keeps {base st : Stepping} {ti : Nat}
    (h : KeepsReporter base st ti) (ids : List String) (why : FailedInput) (carried : Handoff)
    (hValid : ∀ id ∈ ids, id ∈ base.s.tasks.map (·.id) ∧ id ≠ (base.s.tasks.getD ti default).id) :
    KeepsReporter base (returnInputs st ids why carried) ti := by
  unfold returnInputs
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  refine forIn_inv_mem _ _ _ (fun p => KeepsReporter base p ti) h ?_
  intro id hid p hp
  obtain ⟨hm, hn⟩ := hValid id hid
  obtain ⟨hk, hId, hne⟩ := foreignIndex (hp.1.symm ▸ hm) (hp.2.1.symm ▸ hn)
  dsimp only
  split
  · exact hp
  · have hf := returnInput_task_frame p id _ _ carried _ rfl hk hId
    exact ⟨hf.1.trans hp.1, (hf.2 ti (Ne.symm hne)).trans hp.2.1,
      (starts_returnInput_other _ p id _ _ carried (hp.1.symm ▸ hm) hn).trans hp.2.2⟩

private theorem waitAttestation_reporter (st : Stepping) (ti : Nat) (hi : ti < st.s.tasks.length) :
    (waitAttestation st ti).s.tasks.getD ti default = { st.s.tasks.getD ti default with wait := WaitAttestation } := by
  obtain ⟨_, h⟩ := waitAttestation_spec st ti
  rw [h]
  split
  · simp only [putTask, Workflow.getD_set_self hi]
  · rename_i same
    have hw : (st.s.tasks.getD ti default).wait = WaitAttestation := by simpa using same
    generalize he : st.s.tasks.getD ti default = T at hw ⊢
    cases T <;> simp_all

/-- The listed-input prefix keeps the task ids. It changes only the reporter's wait, and only on
the listed-only arm. The subsequent own return therefore has the same reporter and destination. -/
theorem returnAttested_reporter (st : Stepping) (ti : Nat) (c : Handoff) (hi : ti < st.s.tasks.length) :
    let T := st.s.tasks.getD ti default
    let pre := returnAttested st ti c
    pre.2.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
      (pre.2.s.tasks.getD ti default = if pre.1 then { T with wait := WaitAttestation } else T) ∧
      starts T.id pre.2 = starts T.id st := by
  let T := st.s.tasks.getD ti default
  rcases hStep : stepAt T T.«at» with ⟨step, ok⟩
  cases ok
  · simp [returnAttested, T, show stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» =
      (step, false) from hStep]
  let entry := (entryRun st.s.runs T.id T.«at» step.role).1
  let ids := failedInputs st.s T T.«at» entry.entry
  have hStep' : stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» = (step, true) := hStep
  by_cases hn : ids = []
  · simp only [returnAttested, hStep', Id.run_pure, Id.run_bind, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    have hz : ((failedInputs st.s T T.«at» entry.entry).length == 0) = true := by
      change (ids.length == 0) = true
      simp [hn]
    simp only [hz, ↓reduceIte]
    exact ⟨rfl, rfl, rfl⟩
  have hz : (ids.length == 0) = false := by
    simpa only [beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] using hn
  let own := ids.headD "" == T.id
  let foreign := if own then ids.drop 1 else ids
  let base := if !own then waitAttestation st ti else st
  let told := failedTells base T (foreign.filter fun id => !onMain (taskOf base.s.tasks id).1)
  let row := rowAt st.s.rows T.id T.«at» step.role
  let why : FailedInput := { task := T.id, place := T.«at», reviewHead := row.decision.head,
    reviewBody := row.decision.body }
  have hRaw : returnAttested st ti c =
      (!own, if aTaskVerifies st.s.tasks then holdInputs told foreign else returnInputs told foreign why c) := by
    have hz' : ((failedInputs st.s T T.«at» entry.entry).length == 0) = false := hz
    have hOwn : ((failedInputs st.s T T.«at» entry.entry).headD "" == T.id) = own := rfl
    unfold returnAttested
    simp only [Id.run_bind, Id.run_pure, hStep', Bool.not_true, Bool.false_eq_true, hz', hOwn, ↓reduceIte]
    cases ho : own <;> simp [ho, base, foreign, told, failedTells, why, row, T, Id.run_bind, Id.run_pure]
  have hBaseIds : base.s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
    unfold base
    split
    · exact (waitAttestation_shape st ti hi).2.2.2.1
    · rfl
  have hBaseSelf : base.s.tasks.getD ti default = if !own then { T with wait := WaitAttestation } else T := by
    unfold base
    split
    · exact waitAttestation_reporter st ti hi
    · rfl
  have hReporterId : (base.s.tasks.getD ti default).id = T.id := by
    rw [hBaseSelf]; split <;> rfl
  have hBaseStarts : starts T.id base = starts T.id st := by
    unfold base
    split
    · obtain ⟨l, h, hKinds⟩ := (waitAttestation_fields st ti).2.2
      exact starts_after_nonstarts _ st _ l h fun e hm => moot_not_start _ e (hKinds e hm)
    · rfl
  have hValid : ∀ id ∈ foreign, id ∈ base.s.tasks.map (·.id) ∧ id ≠ (base.s.tasks.getD ti default).id := by
    intro id hid
    have he : id ≠ T.id := failedInputs_other (s := st.s) (t := T) (place := T.«at») (entry := entry.entry) id hid
    have hmem : id ∈ ids := by
      unfold foreign at hid
      split at hid
      · exact List.mem_of_mem_drop hid
      · exact hid
    rw [hBaseIds, hReporterId]
    exact ⟨failedForeignInput_found hmem he, he⟩
  have hTold : KeepsReporter base told ti := by
    obtain ⟨ht, -, -, -, -, -, l, he, heKinds⟩ := returnAttested_tells base T
      (foreign.filter fun id => !onMain (taskOf base.s.tasks id).1)
    refine ⟨by rw [show told.s.tasks = base.s.tasks from ht], by rw [show told.s.tasks = base.s.tasks from ht],
      starts_after_nonstarts _ base told l he ?_⟩
    intro e hm
    simp [(heKinds e hm).1, isStart, EffectTell, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
  rw [hRaw]
  dsimp only
  split
  · have hf := holdsForeign_keeps hTold foreign hValid
    have hs := hf.2.2
    rw [hReporterId] at hs
    exact ⟨hf.1.trans hBaseIds, hf.2.1.trans hBaseSelf, hs.trans hBaseStarts⟩
  · have hf := returnsForeign_keeps hTold foreign why c hValid
    have hs := hf.2.2
    rw [hReporterId] at hs
    exact ⟨hf.1.trans hBaseIds, hf.2.1.trans hBaseSelf, hs.trans hBaseStarts⟩


/-- `returnPlace` read as the rule, for a task that stands at a step place. -/
theorem returnPlace_spec (t : Task) (rt : Int64) (hok : (stepAt t t.«at»).2 = true) (hN : t.line.length < 2 ^ 62) :
    ReturnsTo t rt (returnPlace t rt) ∧ returnPlace t rt ≠ 0 := by
  obtain ⟨hs1, hs2⟩ := returnTarget_spec t hN
  have hat := at_ne_zero_of_stepAt hok
  by_cases hr : 0 < rt
  · have hrp : returnPlace t rt = rt := by
      have hr' : rt > 0 := hr
      simp only [returnPlace, hr', ↓reduceIte]
    rw [hrp]
    refine ⟨⟨fun _ => rfl, fun h => absurd hr h, fun h => absurd hr h⟩, ?_⟩
    intro h0
    have h0' : rt = 0 := h0
    rw [h0'] at hr
    exact absurd hr (by decide)
  · have hr' : ¬ rt > 0 := hr
    by_cases hex : ∃ j, ImplBefore t j
    · obtain ⟨j, hq, hjb, hfirst⟩ := hs1 hex
      have hj : (j : Nat) + 1 < 2 ^ 63 := by have := hjb.1; omega
      have hne : returnTarget t ≠ 0 := by rw [hq]; exact ofNat_ne_zero hj
      have hne' : (returnTarget t != 0) = true := by simpa using hne
      have hrp : returnPlace t rt = returnTarget t := by
        simp only [returnPlace, hr', hne', ↓reduceIte]
      rw [hrp]
      exact ⟨⟨fun h => absurd h hr, fun _ _ => ⟨j, hq, hjb, hfirst⟩, fun _ h => absurd hex h⟩, hne⟩
    · have h0 : (returnTarget t != 0) = false := by simp [hs2 hex]
      have hrp : returnPlace t rt = t.«at» := by
        simp only [returnPlace, hr', h0, Bool.false_eq_true, ↓reduceIte]
      rw [hrp]
      exact ⟨⟨fun h => absurd h hr, fun _ h => absurd h hex, fun _ _ => rfl⟩, hat⟩

theorem putTask_getD_ne {l : List Task} {k j : Nat} {u : Task} (h : j ≠ k) :
    (putTask l k u).getD j default = l.getD j default := by
  simp [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm h)]

/-- Entering `u`, written at `k`: only `k` written, `u`'s key kept there, and `u`'s start owed or held. -/
theorem enterAt_spec (st : Stepping) (k : Nat) (u : Task) (c : Handoff) (reason : String) (n : Notice)
    (hkk : (taskIndex st.s.tasks u.id).1 = k) (hk : k < st.s.tasks.length)
    (hid : (st.s.tasks.getD k default).id = u.id)
    (ha : (stepAt u u.«at»).1.phase ≠ Accepting) (hr : (stepAt u u.«at»).1.phase ≠ Retro)
    (hm : (stepAt u u.«at»).1.phase ≠ Merging) :
    let out := enter { st with s.tasks := putTask st.s.tasks k u } u true c reason n
    Frame k (putTask st.s.tasks k u) out.s.tasks ∧ key (out.s.tasks.getD k default) = key u ∧
      starts u.id st < starts u.id out := by
  intro out
  let st1 : Stepping := { st with s.tasks := putTask st.s.tasks k u }
  have hids : st1.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_put hid
  have hidx : (taskIndex st1.s.tasks u.id).1 = k := by rw [taskIndex_of_ids _ hids, hkk]
  have hget : st1.s.tasks.getD k default = u := by
    show (putTask st.s.tasks k u).getD k default = u
    simp [putTask, List.getD_eq_getElem?_getD, hk]
  have hkey : key u = key (st1.s.tasks.getD (taskIndex st1.s.tasks u.id).1 default) := by rw [hidx, hget]
  have hframe := enter_frame st1 u true c reason n hkey
  rw [hidx] at hframe
  exact ⟨hframe, by rw [hframe.key_eq k, hget], enter_starts st1 u true c reason n hkey ha hr hm⟩

theorem working_dest (T : Task) (rt d : Int64) (hsteps : ImplementsAtSteps T) (hN : T.line.length < 2 ^ 62)
    (hw : Working T T.«at») (hwrt : 0 < rt → Working T rt) (hd : ReturnsTo T rt d) : Working T d := by
  obtain ⟨h1, h2, h3⟩ := hd
  by_cases hr : 0 < rt
  · rw [h1 hr]; exact hwrt hr
  · by_cases hex : ∃ j, ImplBefore T j
    · obtain ⟨j, rfl, hjb, -⟩ := h2 hr hex
      unfold Working
      rw [stepAt_place T hjb.1 hN]
      obtain ⟨_, _, himp, hre, hme⟩ := hjb
      exact ⟨(hsteps _ (mem_of_getD_implements himp) himp).1, hre, hme⟩
    · rw [h3 hr hex]; exact hw

theorem return_rule : ReturnRule returnWork := by
  intro before ti rt c reason ended worked hti0 hfirst0 himp hok hN hsteps hw hwrt
  dsimp only
  have hFrame := returnAttested_reporter before ti c hti0
  dsimp only at hFrame
  generalize hRet : returnAttested before ti c = pre at hFrame ⊢
  obtain ⟨held, st⟩ := pre
  cases held
  case true =>
    simp only [↓reduceIte] at hFrame ⊢
    have hout := returnWork_held ti rt c reason ended worked hRet
    have ht : (returnWork before ti rt c reason ended worked).s.tasks = st.s.tasks := by
      rw [hout]; split <;> rfl
    have hc : starts (before.s.tasks.getD ti default).id (returnWork before ti rt c reason ended worked) =
        starts (before.s.tasks.getD ti default).id st := by
      rw [hout]
      split
      · rfl
      · rw [count_emit]
        simp [isStart, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
    rw [ht, hFrame.2.1, hc]
    exact ⟨rfl, rfl, rfl, hFrame.2.2, hout⟩
  simp only [Bool.false_eq_true, ↓reduceIte] at hFrame ⊢
  obtain ⟨hIds, hSelf, -⟩ := hFrame
  have hti : ti < st.s.tasks.length := by
    have hn := congrArg List.length hIds
    simp only [List.length_map] at hn
    rwa [hn]
  have hfirst : (taskIndex st.s.tasks (st.s.tasks.getD ti default).id).1 = ti := by
    rw [hSelf, Rows.taskIndex_of_ids _ hIds]
    exact hfirst0
  rw [← hSelf] at himp hok hN hsteps hw hwrt
  generalize hTdef : st.s.tasks.getD ti default = T at himp hok hN hsteps hw hwrt hfirst
  obtain ⟨hspec, hne⟩ := returnPlace_spec T rt hok hN
  have heq := returnWork_after_inputs ti rt c reason ended worked hRet (by rw [hTdef]; exact hne)
  rw [hTdef] at heq
  let P := returnPlace T rt
  have heq' : returnWork before ti rt c reason ended worked =
      tailOf (leftFrom st T P) ti { T with wait := "", «at» := P, pass := T.pass + 1 } c reason ended
        { worked with result := ResultFailed, returnedTo := P } := heq
  have hLt : (leftFrom st T P).s.tasks = st.s.tasks := leftFrom_tasks st T P
  generalize hLdef : leftFrom st T P = L at heq' hLt
  have hLs : ∀ id, count (isStart id) L = count (isStart id) st := fun id => by
    rw [← hLdef]; exact count_leftFrom _ (moot_not_start id) st T P
  let T2 : Task := { T with wait := "", «at» := P, pass := T.pass + 1 }
  let w : StepRecord := { worked with result := ResultFailed, returnedTo := P }
  let E := enter { L with s.tasks := putTask L.s.tasks ti T2 } T2 true c reason ended
  let endE : Effect := { (default : Effect) with kind := EffectEndStep, step := w }
  have hout : returnWork before ti rt c reason ended worked = (emit E endE).2 := heq'
  rw [hout]
  have hwd : Working T P := working_dest T rt P hsteps hN hw hwrt hspec
  have hs : stepAt T2 T2.«at» = stepAt T P := rfl
  have hkk : (taskIndex L.s.tasks T2.id).1 = ti := by rw [hLt]; exact hfirst
  obtain ⟨hfr, hkey, hst⟩ := enterAt_spec L ti T2 c reason ended hkk (by rw [hLt]; exact hti)
    (by rw [hLt, hTdef]) (by rw [hs]; exact hwd.1) (by rw [hs]; exact hwd.2.1) (by rw [hs]; exact hwd.2.2)
  have hk : key ((emit E endE).2.s.tasks.getD ti default) = key T2 := by rw [emit_tasks]; exact hkey
  simp only [key, Prod.mk.injEq] at hk
  have hat : ((emit E endE).2.s.tasks.getD ti default).«at» = P := hk.2.1
  have hendStart : isStart T.id { endE with id := E.s.lastEffect + 1 } = false := by
    simp [isStart, endE, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
  refine ⟨hat ▸ hspec, hk.2.2.1, ?_, fun j hj => ?_, ?_, ?_⟩
  · show count (isStart T.id) st < count (isStart T.id) (emit E endE).2
    rw [count_emit, hendStart, ← hLs]
    exact hst
  · rw [emit_tasks, ← hLt]
    exact (hfr.2.1 j hj).trans (putTask_getD_ne hj)
  · exact ⟨{ endE with id := E.s.lastEffect + 1 }, by simp [emit], rfl, rfl, hat.symm⟩
  · intro hn
    have hn' : (ended.kind != "") = true := by simpa using hn
    have htold := told_enter ended { L with s.tasks := putTask L.s.tasks ti T2 } T2 true c reason hn'
    obtain ⟨e, he, hp⟩ := List.countP_pos_iff.mp (Nat.lt_of_le_of_lt (Nat.zero_le _) htold)
    refine ⟨e, mem_emit_of_mem _ he, ?_⟩
    simp only [isTold, Bool.and_eq_true, beq_iff_eq, Bool.or_eq_true] at hp
    exact hp

/-- info: 'Workflow.Rows.ReturnRule.return_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms return_rule

end Workflow.Rows.ReturnRule
