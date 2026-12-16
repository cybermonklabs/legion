import Cores.Workflow.Rows.Rerun

/-!
# Row 4 on a failed head: a `head_failed` that returns a task to its own place counts a run again

Open item (b) of row 4 of INFRA-3570's design, with LEGION's call of 21:28Z: where a check fails at the current
head of a task that implements, the task goes back where a failed step that names no step goes back (row 5,
`ReturnsTo`): the first implementing step of its line before its place, else its own place. Where that is its own
place, its step runs again and counts toward the limit `rerunFreshAfter` (H) as a failed step that runs again does
(row 4, `RerunRule` in `Rows/Rerun.lean`): exactly at H the run again starts a fresh agent and the owner is told (the
controller, where the owner works the step); exactly at 2H the controller is told, where the owner does not work
the step (LEGION's call, the sheet's settled question 6, the copy at eb47b5dc). A return to another place sets the
count to 0. The return leaves every other task's agent waits, the wait on open children (unless it becomes `T`'s)
and starts alone, as `RerunRule` states. A `head_failed` at the head of the task's last return makes no second return
(LEGION, 00:01Z): it counts no run again, owes no start and tells no rerun notice.

`RerunHeadFailed` states it over any step function; `rerun_head_failed` proves it of the copy's `step`.
`Faults/RerunHeadFailedIgnored.lean` refutes it for the copy before db9a2752, whose failed head never counted.
-/

namespace Workflow.Rows.RerunHeadFailed

open Workflow Workflow.Rows Workflow.Rows.FailedFix Workflow.Rows.ReturnRule Workflow.Rows.HeadFailed
  Workflow.Rows.Rerun

set_option linter.unusedSimpArgs false

/-! ## The rule -/

/-- Row 4 for a first return of task `T`, at index `ti` of `s`, whose work goes back to `target`, where the step
leaves the state `os` and adds the effects `oe`; `H` is the limit, and the run is again where `target` is `T`'s own
place:

- the count: `T` stands at `target`, its count one more where the run is again, else 0; no other task's count
  changes;
- the other tasks: every agent wait of another task stays as it was, and the step adds none; the wait on open
  children stays as it was, or it is `T`'s and it was `T`'s or held no start; the step adds no start of another
  task;
- the start: the step adds exactly one start of `T`, which begins a new session exactly where the count reaches
  `H` (`0 < H`); where it waits for a busy agent, the agent waits of its episode are `T`'s and hold the same mark,
  and where it waits for open children, `ChildrenWait` is `T`'s and holds the same mark;
- the owner: told once (`rerun-fresh`) exactly where the count reaches `H` and the owner does not work the step;
- the controller: told once (`rerun-controller`) exactly where the count reaches `2H` and the owner does not work
  the step, or reaches `H` and the owner does;
- each such notice whole: the rule's words fix its kind, its recipient (the owner, or no one for the controller),
  the task and the place; the rest follows the copy's `rerunTells`: the role of the step at that place, the text
  (`rerunFreshWords` where the count reaches `H`, `rerunControllerWords` at `2H`, with the count the run again
  reaches), and every other field of the notice and of the effect left at its default;
- the order: such a notice comes after every other effect but the ends of `T`'s open runs. -/
def RerunArm (s : State) (ti : Nat) (T : Task) (target : Int64) (os : State) (oe : List Effect) : Prop :=
  let H := s.rerunFreshAfter
  let T' := os.tasks.getD ti default
  let again := target = T.«at»
  let owner := (stepAt T T.«at»).1.owner = true
  let fresh := 0 < H ∧ again ∧ T.reruns + 1 = H
  T'.«at» = target ∧ (again → T'.reruns = T.reruns + 1) ∧ (¬ again → T'.reruns = 0) ∧
  (∀ j, j ≠ ti → (os.tasks.getD j default).reruns = (s.tasks.getD j default).reruns) ∧
  (∀ w : AgentWaiter, w.task ≠ T.id → (w ∈ os.agentWaiters ↔ w ∈ s.agentWaiters)) ∧
  (os.childrenWait = s.childrenWait ∨
    os.childrenWait.owner = T.id ∧ (s.childrenWait.owner = T.id ∨ s.childrenWait.start = "")) ∧
  oe.countP (freshStart T.id) = (if fresh then 1 else 0) ∧
  oe.countP (staleStart T.id) = (if fresh then 0 else 1) ∧
  (∀ e ∈ oe, isAnyStart e = true → e.owe.task = T.id) ∧
  (∀ e ∈ oe, isStart T.id e = true → e.kind = EffectAwaitAgent →
    (∃ w ∈ os.agentWaiters, w.episode = e.id) ∧
    ∀ w ∈ os.agentWaiters, w.episode = e.id → w.task = T.id ∧ (w.start.fresh = true ↔ fresh)) ∧
  (∀ e ∈ oe, isStart T.id e = true → e.kind = EffectAwaitChildren →
    os.childrenWait.owner = T.id ∧ (os.childrenWait.fresh = true ↔ fresh)) ∧
  oe.countP (isNoticeOf NoticeRerunFresh) = (if fresh ∧ ¬ owner then 1 else 0) ∧
  (∀ e ∈ oe, isNoticeOf NoticeRerunFresh e = true →
    e = { (default : Effect) with
      id := e.id
      kind := EffectNotice
      notice := { (default : Notice) with
        to := s.owner, kind := NoticeRerunFresh, task := T.id, place := T.«at»
        role := (stepAt T T.«at»).1.role
        why := rerunFreshWords s.issue T.id T.«at» (stepAt T T.«at»).1.role (T.reruns + 1) } }) ∧
  oe.countP (isNoticeOf NoticeRerunController) =
    (if 0 < H ∧ again ∧ ((T.reruns + 1 = 2 * H ∧ ¬ owner) ∨ (T.reruns + 1 = H ∧ owner)) then 1 else 0) ∧
  (∀ e ∈ oe, isNoticeOf NoticeRerunController e = true →
    e = { (default : Effect) with
      id := e.id
      kind := EffectNotice
      notice := { (default : Notice) with
        to := "", kind := NoticeRerunController, task := T.id, place := T.«at»
        role := (stepAt T T.«at»).1.role
        why := if T.reruns + 1 = H then
            rerunFreshWords s.issue T.id T.«at» (stepAt T T.«at»).1.role (T.reruns + 1)
          else rerunControllerWords s.issue T.id T.«at» (stepAt T T.«at»).1.role (T.reruns + 1) } }) ∧
  (∀ e ∈ oe, isRerunNotice e = true → ∃ pre ends, oe = pre ++ e :: ends ∧ ∀ x ∈ ends, x.kind = EffectEndStep)

/-- Row 4 for a `head_failed` at the current head of task `T` (`CurrentHead`), where the step function `f` leaves
`out`. At the head of `T`'s last return, no task's count of runs again changes, and the step owes no start and
tells no rerun notice. Otherwise, where `T` implements, the return is as `RerunArm` says for `target`, the place a
failed step that names no step goes back to (row 5, `ReturnsTo`): the first implementing step of `T`'s line before
its place (`ImplBefore`), else `T`'s own place. The hypotheses:

- `T`'s line is shorter than `2 ^ 62`: its places are Int64 (`returnPlace_spec`);
- `IdsBelow` and `IdsRoom` of the state the step starts from, the state's contract on effect ids that `RerunRule`
  takes: the copy marks fresh the first agent wait of the new `await_agent`'s episode, another task's where a wait
  of the state holds that id;
- `target` is a working step: entering the acceptance, the retro or the merge owes no start or holds it otherwise. -/
def RerunHeadFailed (f : StepFn) : Prop :=
  ∀ (s : State) (at_ : Core.Time) (hf : HeadFailed), CurrentHead s hf →
    let ti := (taskIndex s.tasks hf.task).1
    let T := s.tasks.getD ti default
    let out := f s (NewHeadFailed at_ hf)
    (T.lastReturn.head = hf.head →
      (∀ j, (out.1.tasks.getD j default).reruns = (s.tasks.getD j default).reruns) ∧
      out.2.countP isAnyStart = 0 ∧ out.2.countP isRerunNotice = 0) ∧
    (T.lastReturn.head ≠ hf.head → implements T = true → T.line.length < 2 ^ 62 →
      IdsBelow { s := s, effects := [], «at» := at_ } → IdsRoom { s := s, effects := [], «at» := at_ } →
      ∀ target, FailedFix.ReturnsTo T 0 target → Working T target →
      RerunArm s ti T target out.1 out.2)

/-! ## The place the work goes back to -/

/-- `ReturnsTo` names one place: the first implementing step before the task's place, else its own place. -/
theorem returnsTo_unique {T : Task} {a b : Int64} (ha : FailedFix.ReturnsTo T 0 a) (hb : FailedFix.ReturnsTo T 0 b) :
    a = b := by
  have h0 : ¬ (0 : Int64) < 0 := by decide
  by_cases hi : ∃ j, ImplBefore T j
  · obtain ⟨j1, rfl, h1, hl1⟩ := ha.2.1 h0 hi
    obtain ⟨j2, rfl, h2, hl2⟩ := hb.2.1 h0 hi
    rcases Nat.lt_trichotomy j1 j2 with h | h | h
    · exact absurd h1 (hl2 j1 h)
    · rw [h]
    · exact absurd h2 (hl1 j2 h)
  · rw [ha.2.2 h0 hi, hb.2.2 h0 hi]

/-! ## What the copy's pieces write -/

theorem emit_effects (x : Stepping) (e : Effect) :
    (emit x e).2.effects = x.effects ++ [{ e with id := x.s.lastEffect + 1 }] := by
  simp [emit]

/-- Ending a task's open runs adds only ends of runs and keeps the tasks, the agent waits and the wait on open
children. -/
theorem endOpenRuns_shape (st : Stepping) (id : String) (place target : Int64) :
    ∃ ends, (endOpenRuns st id place target).effects = st.effects ++ ends ∧ (∀ x ∈ ends, x.kind = EffectEndStep) ∧
      (endOpenRuns st id place target).s.tasks = st.s.tasks ∧
      (endOpenRuns st id place target).s.agentWaiters = st.s.agentWaiters ∧
      (endOpenRuns st id place target).s.childrenWait = st.s.childrenWait := by
  unfold endOpenRuns
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  refine forIn_inv _ _ _ (fun x : Stepping => ∃ ends, x.effects = st.effects ++ ends ∧
      (∀ y ∈ ends, y.kind = EffectEndStep) ∧ x.s.tasks = st.s.tasks ∧ x.s.agentWaiters = st.s.agentWaiters ∧
      x.s.childrenWait = st.s.childrenWait) ⟨[], by simp, by simp, rfl, rfl, rfl⟩ (fun r x hx => ?_)
  obtain ⟨ends, he, hk, ht, hw, hc⟩ := hx
  split
  · simp only [ForInStep.val]
    refine ⟨ends ++ [_], by rw [emit_effects, he, List.append_assoc], fun y hy => ?_, ht, hw, hc⟩
    rcases List.mem_append.mp hy with hy | hy
    · exact hk y hy
    · rw [List.mem_singleton.mp hy]
  · exact ⟨ends, he, hk, ht, hw, hc⟩

/-- `mootOwed` mints one id per withdrawal, and withdraws or keeps each task owed, never both. -/
theorem mootOwed_room (q : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    ∃ ms : List Effect, (mootOwed q m by_).s.lastEffect = q.s.lastEffect + Int64.ofNat ms.length ∧
      ms.length + (mootOwed q m by_).s.owed.length ≤ q.s.owed.length := by
  let P : List Owed → Stepping × List Owed → Prop := fun done r =>
    ∃ ms : List Effect, r.1.effects = q.effects ++ ms ∧ r.1.s.lastEffect = q.s.lastEffect + Int64.ofNat ms.length ∧
      ms.length + r.2.length ≤ done.length ∧ r.1.s.owed = q.s.owed
  unfold mootOwed
  simp only [Id.run_bind]
  generalize hr : (forIn q.s.owed (q, ([] : List Owed)) _ : Id (Stepping × List Owed)) = r
  have hP : P q.s.owed r := by
    rw [← hr]
    refine forIn_prefix _ _ _ P ⟨[], by simp, by simp, by simp, rfl⟩ ?_
    intro done o rest b _ hb
    obtain ⟨ms, h1, h2, h3, h4⟩ := hb
    split
    · exact ⟨_, rfl, ms, h1, h2, by simp only [List.length_append, List.length_singleton]; omega, h4⟩
    · exact ⟨_, rfl, _, (EnterExact.emit_count _ h1 h2).1, (EnterExact.emit_count _ h1 h2).2,
        by simp only [List.length_append, List.length_singleton]; omega, h4⟩
  obtain ⟨ms, h1, h2, h3, h4⟩ := hP
  split
  · exact ⟨ms, h2, h3⟩
  · rename_i hne
    have hl : (Id.run r).2.length = (Id.run r).1.s.owed.length := by simpa using hne
    change r.2.length = r.1.s.owed.length at hl
    refine ⟨ms, h2, ?_⟩
    show ms.length + r.1.s.owed.length ≤ q.s.owed.length
    rw [h4] at hl ⊢
    omega

/-- What a current `head_failed` does first, before it looks at the task (`prefixOf`): withdraw the task's owed
starts and forget its running agent. It keeps the tasks, the agent waits, the issue, the owner, the limit and the
wait on open children, adds only withdrawals, and keeps the contract on effect ids. -/
theorem prefix_shape (s : State) (at_ : Core.Time) (T : Task) (hib : IdsBelow { s := s, effects := [], «at» := at_ })
    (hio : IdsRoom { s := s, effects := [], «at» := at_ }) :
    let P := prefixOf s at_ T
    P.s.tasks = s.tasks ∧ P.s.agentWaiters = s.agentWaiters ∧ P.s.issue = s.issue ∧ P.s.owner = s.owner ∧
      P.s.rerunFreshAfter = s.rerunFreshAfter ∧ P.s.childrenWait = s.childrenWait ∧
      (∀ e ∈ P.effects, e.kind = EffectMoot) ∧ IdsBelow P ∧ IdsRoom P := by
  intro P
  let st0 : Stepping := { s := s, effects := [], «at» := at_ }
  let m : Owed → Bool := fun o => o.task == T.id
  obtain ⟨ra, hra, -, -⟩ := EnterExact.forget_eq (mootOwed st0 m Core.EntrySuperseded) T.id
  have hP : P = { mootOwed st0 m Core.EntrySuperseded with s.runningAgents := ra } := hra
  obtain ⟨ow, L, ms, hm, hms⟩ := EnterExact.mootOwed_eq st0 m Core.EntrySuperseded
  obtain ⟨ms', hL, hsum⟩ := mootOwed_room st0 m Core.EntrySuperseded
  have hsum' : ms'.length + P.s.owed.length ≤ s.owed.length := by rw [hP]; exact hsum
  have hroom : s.lastEffect.toInt + s.owed.length + s.agentWaiters.length < 2 ^ 63 - 1 := hio.2
  have hzero : 0 ≤ s.lastEffect.toInt := hio.1
  have hLt : P.s.lastEffect.toInt = s.lastEffect.toInt + ms'.length := by
    rw [hP]
    show (mootOwed st0 m Core.EntrySuperseded).s.lastEffect.toInt = _
    rw [hL]
    exact EnterExact.toInt_add_ofNat _ _ hzero (by show s.lastEffect.toInt + ms'.length < 2 ^ 63; omega)
  have hW : P.s.agentWaiters = s.agentWaiters := by rw [hP, hm]
  refine ⟨by rw [hP, hm], hW, by rw [hP, hm], by rw [hP, hm], by rw [hP, hm], by rw [hP, hm], fun e he => ?_,
    fun w hw => ?_, ?_, ?_⟩
  · rw [hP, hm] at he
    have he' : e ∈ ms := by
      rcases List.mem_append.mp he with h | h
      · cases h
      · exact h
    obtain ⟨o, -, -, he''⟩ := hms e he'
    rw [he'']
  · rw [hW] at hw
    have h1 : w.episode.toInt ≤ s.lastEffect.toInt := Int64.le_iff_toInt_le.mp (hib w hw)
    exact Int64.le_iff_toInt_le.mpr (by rw [hLt]; omega)
  · rw [hLt]; omega
  · rw [hLt, hW]
    omega

/-! ## A failed head at the head of the last return -/

theorem repeat_spec (s : State) (at_ : Core.Time) (ti : Nat) (t : Task) (hf : HeadFailed)
    (ht : t.reruns = (s.tasks.getD ti default).reruns) :
    (∀ j, ((repeatHeadFailed s at_ ti t hf).1.tasks.getD j default).reruns = (s.tasks.getD j default).reruns) ∧
    ∀ e ∈ (repeatHeadFailed s at_ ti t hf).2, e.kind = EffectTell := by
  unfold repeatHeadFailed
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  split
  · exact ⟨fun _ => rfl, fun e he => by cases he⟩
  · dsimp only
    refine forIn_inv _ _ _ (fun x : Stepping => (∀ j, (x.s.tasks.getD j default).reruns =
        (s.tasks.getD j default).reruns) ∧ ∀ e ∈ x.effects, e.kind = EffectTell)
      ⟨fun j => reruns_put_same _ _ _ (by exact ht) j, fun e he => by cases he⟩ (fun _ x hx => ?_)
    split
    · refine ⟨hx.1, fun e he => ?_⟩
      simp only [ForInStep.val] at he
      rw [emit_effects] at he
      rcases List.mem_append.mp he with he | he
      · exact hx.2 e he
      · rw [List.mem_singleton.mp he]
    · exact hx

theorem headFailed_repeat (s : State) (at_ : Core.Time) (hf : HeadFailed) (h : CurrentHead s hf)
    (hr : (named s hf).lastReturn.head = hf.head) :
    headFailed s at_ hf = repeatHeadFailed s at_ (taskIndex s.tasks hf.task).1 (named s hf) hf := by
  obtain ⟨hm, hl, hne, hph, hrun, hok⟩ := h
  have e1 := (taskIndex_found_iff _ _).mpr hm
  have e3 : (hf.head == "") = false := by simpa using hne
  have e4 : (hf.head != (named s hf).pullHead) = false := by simpa using hph
  have e5 : ((named s hf).state == TaskRunning || (named s hf).state == TaskPassed) = true := by
    rcases hrun with h | h <;> rw [h] <;> decide
  have e6 : ((named s hf).lastReturn.head == hf.head) = true := by simpa using hr
  simp only [named] at e4 e5 e6 hok
  unfold headFailed
  simp only [Id.run_bind, id_pure, id_run, id_bind, e1, hl, e3, e4, e5, e6, hok, Bool.not_true, Bool.or_false,
    Bool.false_or, Bool.false_eq_true, ↓reduceIte]

/-! ## A first return of a task that implements -/

/-- The arm of `headFailed` for a task that implements, from its count of the round on, as the copy writes it. -/
def armCode (st : Stepping) (ti : Nat) (counted : Task) (tells : List Effect) (again : Bool) (id why : String)
    (place target : Int64) : State × List Effect := Id.run do
  let mut st := { st with s.tasks := putTask st.s.tasks ti counted }
  let owed := st.effects.length
  st := enter st counted true default why default
  let (fresh, rerunTold) := rerunTells st.s counted again
  if fresh then
    let (effects, waited, held) := oweFreshFrom st.effects owed id
    st := { st with effects }
    if let some episode := waited then st := setAgentWaitFresh st episode
    if held then st := setChildrenWaitFresh st id
  for e in tells ++ rerunTold do
    st := (emit st e).2
  st := endOpenRuns st id place target
  return (st.s, st.effects)

theorem armCode_eq (st : Stepping) (ti : Nat) (counted : Task) (tells : List Effect) (again : Bool)
    (id why : String) (place target : Int64) :
    armCode st ti counted tells again id why place target =
      let r := endOpenRuns (rerunTail (enter { st with s.tasks := putTask st.s.tasks ti counted } counted true default
        why default) st.effects.length id counted again tells) id place target
      (r.s, r.effects) := by
  unfold armCode rerunTail markFresh tellsLoop
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  generalize enter { st with s.tasks := putTask st.s.tasks ti counted } counted true default why default = E
  generalize rerunTells E.s counted again = R
  obtain ⟨fresh, told⟩ := R
  cases fresh
  · rfl
  · generalize oweFreshFrom E.effects st.effects.length id = r
    obtain ⟨effects, waited, held⟩ := r
    cases waited <;> cases held <;> rfl

set_option maxHeartbeats 2000000 in
theorem headFailed_arm (s : State) (at_ : Core.Time) (hf : HeadFailed) (h : CurrentHead s hf)
    (hr : (named s hf).lastReturn.head ≠ hf.head) (himp : implements (named s hf) = true) :
    headFailed s at_ hf =
      let T := named s hf
      let target := (returnPlace T 0).1
      let again := target == T.«at»
      let T2 : Task := { T with
        «at» := target, state := TaskRunning, wait := "", pass := T.pass + 1, passedHead := "",
        reruns := if again = true then T.reruns + 1 else 0, lastReturn := { head := hf.head, failing := hf.failing } }
      let ct := countRound (prefixOf s at_ T).s T2 (ownPull T) T.«at»
      armCode (prefixOf s at_ T) (taskIndex s.tasks hf.task).1 ct.1 ct.2 again T.id
        (headFailedWords s.issue T.id hf) T.«at» target := by
  obtain ⟨hm, hl, hne, hph, hrun, hok⟩ := h
  have e1 := (taskIndex_found_iff _ _).mpr hm
  have e3 : (hf.head == "") = false := by simpa using hne
  have e4 : (hf.head != (named s hf).pullHead) = false := by simpa using hph
  have e5 : ((named s hf).state == TaskRunning || (named s hf).state == TaskPassed) = true := by
    rcases hrun with h | h <;> rw [h] <;> decide
  have e6 : ((named s hf).lastReturn.head == hf.head) = false := by simpa using hr
  simp only [named] at e4 e5 e6 hok himp
  unfold headFailed armCode
  simp only [Id.run_bind, id_pure, id_run, id_bind, e1, hl, e3, e4, e5, e6, hok, himp, Bool.not_true, Bool.or_false,
    Bool.false_or, Bool.false_eq_true, ↓reduceIte]
  rfl

/-- The arm with its counted task and the round's tells abstracted: what `arm_spec` reads off them. -/
theorem headFailed_split (s : State) (at_ : Core.Time) (hf : HeadFailed) (h : CurrentHead s hf)
    (hr : (named s hf).lastReturn.head ≠ hf.head) (himp : implements (named s hf) = true) :
    ∃ ct1 tells, ct1.id = (named s hf).id ∧ ct1.«at» = (returnPlace (named s hf) 0).1 ∧
      ct1.line = (named s hf).line ∧
      ct1.reruns = (if ((returnPlace (named s hf) 0).1 == (named s hf).«at») = true then (named s hf).reruns + 1
        else 0) ∧
      Quiet tells ∧ (∀ e ∈ tells, isRerunNotice e = false) ∧
      headFailed s at_ hf =
        let P := prefixOf s at_ (named s hf)
        let out := endOpenRuns (rerunTail (enter { P with s.tasks := putTask P.s.tasks (taskIndex s.tasks hf.task).1 ct1 }
            ct1 true default (headFailedWords s.issue (named s hf).id hf) default) P.effects.length (named s hf).id ct1
            ((returnPlace (named s hf) 0).1 == (named s hf).«at») tells)
          (named s hf).id (named s hf).«at» (returnPlace (named s hf) 0).1
        (out.s, out.effects) := by
  let T2 : Task := { named s hf with
    «at» := (returnPlace (named s hf) 0).1, state := TaskRunning, wait := "", pass := (named s hf).pass + 1,
    passedHead := "",
    reruns := if ((returnPlace (named s hf) 0).1 == (named s hf).«at») = true then (named s hf).reruns + 1 else 0,
    lastReturn := { head := hf.head, failing := hf.failing } }
  let ct := countRound (prefixOf s at_ (named s hf)).s T2 (ownPull (named s hf)) (named s hf).«at»
  have hck := countRound_key (prefixOf s at_ (named s hf)).s T2 (ownPull (named s hf)) (named s hf).«at»
  refine ⟨ct.1, ct.2, hck.1, hck.2.1, hck.2.2.2.2, by rw [countRound_reruns],
    countRound_tells _ _ _ _, fun e he => cap_not_rerun (countRound_isCap _ _ _ _ e he), ?_⟩
  rw [headFailed_arm s at_ hf h hr himp, armCode_eq]

/-- The arm, read as the rule: what a first return of a task that implements leaves, from what it found. -/
theorem arm_spec (s : State) (P : Stepping) (ti : Nat) (T ct1 : Task) (tells : List Effect) (target : Int64)
    (why : String) (hPt : P.s.tasks = s.tasks) (hPw : P.s.agentWaiters = s.agentWaiters) (hPi : P.s.issue = s.issue)
    (hPo : P.s.owner = s.owner) (hPH : P.s.rerunFreshAfter = s.rerunFreshAfter)
    (hPc : P.s.childrenWait = s.childrenWait) (hPe : ∀ e ∈ P.effects, e.kind = EffectMoot) (hib : IdsBelow P)
    (hio : IdsRoom P) (hti : (taskIndex s.tasks T.id).1 = ti) (hlt : ti < s.tasks.length)
    (hT : s.tasks.getD ti default = T) (hcid : ct1.id = T.id) (hcat : ct1.«at» = target)
    (hcline : ct1.line = T.line) (hcr : ct1.reruns = if (target == T.«at») = true then T.reruns + 1 else 0)
    (hq : Quiet tells) (hcap : ∀ e ∈ tells, isRerunNotice e = false) (hwt : Working T target) :
    let out := endOpenRuns (rerunTail (enter { P with s.tasks := putTask P.s.tasks ti ct1 } ct1 true default why
      default) P.effects.length T.id ct1 (target == T.«at») tells) T.id T.«at» target
    RerunArm s ti T target out.s out.effects := by
  intro out
  let st3 : Stepping := { P with s.tasks := putTask P.s.tasks ti ct1 }
  let E := enter st3 ct1 true default why default
  let ag := target == T.«at»
  let R := rerunTells E.s ct1 ag
  let L := rerunTail E P.effects.length ct1.id ct1 ag tells
  have hout : out = endOpenRuns L T.id T.«at» target := by
    show endOpenRuns (rerunTail E P.effects.length T.id ct1 ag tells) T.id T.«at» target =
      endOpenRuns (rerunTail E P.effects.length ct1.id ct1 ag tells) T.id T.«at» target
    rw [hcid]
  have hPids : P.s.tasks.map (·.id) = s.tasks.map (·.id) := by rw [hPt]
  have hkk : (taskIndex P.s.tasks ct1.id).1 = ti := by rw [taskIndex_of_ids _ hPids, hcid, hti]
  have hk : ti < P.s.tasks.length := by rw [hPt]; exact hlt
  have hid : (P.s.tasks.getD ti default).id = ct1.id := by rw [hPt, hT, hcid]
  have hwc : Working ct1 ct1.«at» := by
    unfold Working at hwt ⊢
    rw [hcat, stepAt_congr hcline]
    exact hwt
  obtain ⟨hEo, hEr, hFw, hFc, m, hm, hfr, hst, hcnt, hmem, hst2, hlast, hwait, hchild⟩ :=
    rerun_tail default P ti ct1 default why ag tells hkk hk hid hwc.1 hwc.2.1 hwc.2.2 hq hib hio
  obtain ⟨ends, hOe, hOk, hOt, hOw, hOcw⟩ := endOpenRuns_shape L T.id T.«at» target
  have hLt : L.s.tasks = E.s.tasks := rerunTail_tasks _ _ _ _ _ _
  have heff : out.effects = P.effects ++ m ++ ends := by rw [hout, hOe, hm]
  have hEi : E.s.issue = s.issue := (enter_issue st3 ct1 true default why default).trans hPi
  have hEo' : E.s.owner = s.owner := hEo.trans hPo
  have hEH : E.s.rerunFreshAfter = s.rerunFreshAfter := hEr.trans hPH
  obtain ⟨hR1, hRf, hRc, hRe, hR0⟩ := rerunTells_spec E.s ct1 ag
  rw [hEH] at hR1 hRf hRc
  -- the task at `ti` after the entry: `ct1`'s place and count
  have h3ids : st3.s.tasks.map (·.id) = P.s.tasks.map (·.id) := ids_put hid
  have h3k : (taskIndex st3.s.tasks ct1.id).1 = ti := by rw [taskIndex_of_ids _ h3ids, hkk]
  have h3g : st3.s.tasks.getD ti default = ct1 := putTask_getD_same hk
  have hfr3 := enter_frame st3 ct1 true default why default (by rw [h3k, h3g])
  rw [h3k] at hfr3
  have hEat : (E.s.tasks.getD ti default).«at» = ct1.«at» := by
    have := hfr3.key_eq ti
    rw [h3g] at this
    exact congrArg (fun k => k.2.1) this
  have hErr : (E.s.tasks.getD ti default).reruns = ct1.reruns := by
    rcases enter_reruns st3 ct1 true default why default ti with h | h
    · rw [h, h3g]
    · exact h
  have hos : out.s.tasks = E.s.tasks := by rw [hout, hOt, hLt]
  have hagain : (target == T.«at») = true ↔ target = T.«at» := beq_iff_eq
  have hstep : target = T.«at» → stepAt ct1 ct1.«at» = stepAt T T.«at» := fun h => by
    rw [hcat, stepAt_congr hcline, h]
  have hrr : target = T.«at» → ct1.reruns = T.reruns + 1 := fun h => by rw [hcr]; simp [h]
  have hfresh : R.1 = true ↔ (0 < s.rerunFreshAfter ∧ target = T.«at» ∧ T.reruns + 1 = s.rerunFreshAfter) := by
    rw [hR1]
    constructor
    · rintro ⟨h0, h1, h2⟩
      have h1' := hagain.mp h1
      exact ⟨h0, h1', by rw [← hrr h1']; exact h2⟩
    · rintro ⟨h0, h1, h2⟩
      exact ⟨h0, hagain.mpr h1, by rw [hrr h1]; exact h2⟩
  have hsa : ∀ (id : String) (e : Effect), isStart id e = true → isAnyStart e = true := by
    intro id e h
    simp only [isStart, Bool.and_eq_true] at h
    exact h.1
  -- the effects before and after the return's own are withdrawals and ends of runs
  have hloc : ∀ e ∈ out.effects, (isAnyStart e = true ∨ e.kind = EffectNotice) → e ∈ m := by
    intro e he hs
    rw [heff] at he
    simp only [List.mem_append] at he
    rcases he with (he | he) | he
    · exfalso
      have hk := hPe e he
      rcases hs with hs | hs
      · simp [isAnyStart, hk, EffectMoot, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren] at hs
      · rw [hk] at hs; exact absurd hs (by decide)
    · exact he
    · exfalso
      have hk := hOk e he
      rcases hs with hs | hs
      · simp [isAnyStart, hk, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren] at hs
      · rw [hk] at hs; exact absurd hs (by decide)
  have hnk : ∀ (k : String) (e : Effect), isNoticeOf k e = true → e.kind = EffectNotice := by
    intro k e h
    simp only [isNoticeOf, Bool.and_eq_true, beq_iff_eq] at h
    exact h.1
  have hrk : ∀ e : Effect, isRerunNotice e = true → e.kind = EffectNotice := by
    intro e h
    simp only [isRerunNotice, Bool.or_eq_true] at h
    rcases h with h | h
    · exact hnk _ e h
    · exact hnk _ e h
  have hcount : ∀ p : Effect → Bool, (∀ e, e.kind = EffectMoot → p e = false) →
      (∀ e, e.kind = EffectEndStep → p e = false) → out.effects.countP p = m.countP p := by
    intro p h1 h2
    have z1 : P.effects.countP p = 0 := List.countP_eq_zero.mpr (fun e he => by simp [h1 e (hPe e he)])
    have z2 : ends.countP p = 0 := List.countP_eq_zero.mpr (fun e he => by simp [h2 e (hOk e he)])
    rw [heff, List.countP_append, List.countP_append, z1, z2]
    omega
  have hEnR : ∀ e, EnterEffect default e → isRerunNotice e = false :=
    fun e he => enter_not_rerun (n := default) (by decide) (by decide) he
  have hcntN : ∀ k, (k = NoticeRerunFresh ∨ k = NoticeRerunController) →
      out.effects.countP (isNoticeOf k) = R.2.countP (isNoticeOf k) := by
    intro k hk
    have hk' : ∀ e, isNoticeOf k e = true → isRerunNotice e = true := by
      rcases hk with rfl | rfl <;> intro e h <;> simp [isRerunNotice, h]
    rw [hcount (isNoticeOf k) (fun e h => by simp [isNoticeOf, h, EffectMoot, EffectNotice])
        (fun e h => by simp [isNoticeOf, h, EffectEndStep, EffectNotice]),
      hcnt (isNoticeOf k) (fun _ => rfl) (fun _ _ => rfl) (fun e he => by
        cases h : isNoticeOf k e
        · rfl
        · have := hEnR e he; rw [hk' e h] at this; cases this),
      List.countP_append,
      List.countP_eq_zero.mpr (fun e he h => by have := hk' e h; rw [hcap e he] at this; cases this)]
    exact Nat.zero_add _
  have hwhole : ∀ e ∈ out.effects, isRerunNotice e = true → ∃ f ∈ R.2, ∃ i, e = { f with id := i } := by
    intro e he hr
    rcases hmem e (hloc e he (Or.inr (hrk e hr))) with h | h | ⟨f, hf, i, rfl⟩
    · rw [hEnR e h] at hr; cases hr
    · have hk0 := hrk e hr
      rcases kind_of_start h with hk | hk | hk <;> rw [hk] at hk0 <;> exact absurd hk0 (by decide)
    · refine ⟨f, ?_, i, rfl⟩
      rcases List.mem_append.mp hf with hf | hf
      · exfalso
        have := hcap f hf
        change isRerunNotice f = true at hr
        rw [this] at hr
        cases hr
      · exact hf
  unfold RerunArm
  simp only []
  refine ⟨?_, fun ha => ?_, fun ha => ?_, fun j hj => ?_, fun w hw => ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    ?_⟩
  · rw [hos, hEat, hcat]
  · rw [hos, hErr, hrr ha]
  · rw [hos, hErr, hcr]
    simp [ha]
  · rw [hos, (hfr3.2.1 j hj), putTask_getD_ne hj, hPt]
  · rw [hout, hOw, ← hPw]
    exact hFw w (by rw [hcid]; exact hw)
  · rw [hout, hOcw, ← hPc, ← hcid]
    exact hFc
  · rw [hcount (freshStart T.id)
        (fun e h => by simp [freshStart, isStart, h, EffectMoot, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren])
        (fun e h => by simp [freshStart, isStart, h, EffectEndStep, EffectOweTask, EffectAwaitAgent,
          EffectAwaitChildren]), ← hcid, hfr]
    exact ite_iff hfresh 1 0
  · rw [hcount (staleStart T.id)
        (fun e h => by simp [staleStart, isStart, h, EffectMoot, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren])
        (fun e h => by simp [staleStart, isStart, h, EffectEndStep, EffectOweTask, EffectAwaitAgent,
          EffectAwaitChildren]), ← hcid, hst]
    exact ite_iff hfresh 0 1
  · intro e he hs
    rw [← hcid]
    exact hst2 e (hloc e he (Or.inl hs)) hs
  · intro e he hs hk
    have heM := hloc e he (Or.inl (hsa _ _ hs))
    have ht : e.owe.task = ct1.id := by
      rw [hcid]; simp only [isStart, Bool.and_eq_true, beq_iff_eq] at hs; exact hs.2
    obtain ⟨hex, hall⟩ := hwait e heM hk ht
    rw [hout, hOw]
    refine ⟨hex, fun w hw hwe => ?_⟩
    obtain ⟨h1, h2⟩ := hall w hw hwe
    exact ⟨h1.trans hcid, by rw [h2]; exact hfresh⟩
  · intro e he hs hk
    have heM := hloc e he (Or.inl (hsa _ _ hs))
    have ht : e.owe.task = ct1.id := by
      rw [hcid]; simp only [isStart, Bool.and_eq_true, beq_iff_eq] at hs; exact hs.2
    obtain ⟨h1, h2⟩ := hchild e heM hk ht
    rw [hout, hOcw]
    exact ⟨h1.trans hcid, by rw [h2]; exact hfresh⟩
  · rw [hcntN _ (Or.inl rfl), hRf]
    refine ite_iff ⟨fun ⟨h0, h1, h2, h3⟩ => ?_, fun ⟨⟨h0, h1, h2⟩, h3⟩ => ?_⟩ 1 0
    · have h1' := hagain.mp h1
      exact ⟨⟨h0, h1', by rw [← hrr h1']; exact h2⟩, by rw [← hstep h1']; exact h3⟩
    · exact ⟨h0, hagain.mpr h1, by rw [hrr h1]; exact h2, by rw [hstep h1]; exact h3⟩
  · intro e he hn
    obtain ⟨f, hfR, i, rfl⟩ := hwhole e he (by simp [isRerunNotice, hn])
    obtain ⟨-, hA, hff, -⟩ := hRe f hfR
    have h1 := hagain.mp hA
    rw [hff hn, hstep h1, hEo', hEi, hcid, hcat, h1, hrr h1]
    all_goals rfl
  · rw [hcntN _ (Or.inr rfl), hRc]
    refine ite_iff ⟨fun ⟨h0, h1, h2⟩ => ?_, fun ⟨h0, h1, h2⟩ => ?_⟩ 1 0
    · have h1' := hagain.mp h1
      refine ⟨h0, h1', ?_⟩
      rw [← hrr h1', ← hstep h1']
      exact h2
    · refine ⟨h0, hagain.mpr h1, ?_⟩
      rw [hrr h1, hstep h1]
      exact h2
  · intro e he hn
    obtain ⟨f, hfR, i, rfl⟩ := hwhole e he (by simp [isRerunNotice, hn])
    obtain ⟨-, hA, -, hfc⟩ := hRe f hfR
    have h1 := hagain.mp hA
    rw [hfc hn, hstep h1, hEi, hEH, hcid, hcat, h1, hrr h1]
    all_goals rfl
  · intro e he hr
    have heM := hloc e he (Or.inr (hrk e hr))
    obtain ⟨f, hfR, i, hfe⟩ := hwhole e he hr
    obtain ⟨r, hr1⟩ : ∃ r, R.2 = [r] := by
      rcases hR0 with h | h
      · rw [h] at hfR; cases hfR
      · exact h
    obtain ⟨m0, j, hm0⟩ := hlast r hr1
    have hrR : isRerunNotice r = true := (hRe r (by rw [hr1]; exact List.mem_singleton_self r)).1
    have hcR : m.countP isRerunNotice = 1 := by
      rw [hcnt isRerunNotice (fun _ => rfl) (fun _ _ => rfl) hEnR, List.countP_append,
        List.countP_eq_zero.mpr (fun e he h => by rw [hcap e he] at h; cases h), hr1]
      simp [hrR]
    rw [hm0, List.countP_append] at hcR
    have hr' : isRerunNotice { r with id := j } = true := hrR
    simp only [List.countP_singleton, hr', ↓reduceIte] at hcR
    have h0 : m0.countP isRerunNotice = 0 := by omega
    rw [hm0] at heM
    rcases List.mem_append.mp heM with he' | he'
    · exact absurd (List.countP_pos_iff.mpr ⟨e, he', hr⟩) (by omega)
    · refine ⟨P.effects ++ m0, ends, ?_, hOk⟩
      rw [heff, hm0, List.mem_singleton.mp he']
      simp only [List.append_assoc, List.singleton_append]

theorem taskIndex_found' {l : List Task} {id : String} (h : (taskIndex l id).2 = true) :
    (taskIndex l id).1 < l.length ∧ (l.getD (taskIndex l id).1 default).id = id := by
  rw [taskIndex_eq] at h ⊢
  cases hi : firstIndex id (l.map (·.id)) with
  | none => simp [hi] at h
  | some k =>
    have hg := firstIndex_some_get hi
    simp only [List.getElem?_map, Option.map_eq_some_iff] at hg
    obtain ⟨u, hu, hid⟩ := hg
    simp only [Option.map_some, Option.getD_some]
    exact ⟨(List.getElem?_eq_some_iff.mp hu).1, by simp [List.getD_eq_getElem?_getD, hu, hid]⟩

/-- Row 4 on a failed head, of the copy. -/
theorem rerun_head_failed : RerunHeadFailed step := by
  intro s at_ hf h
  simp only []
  rw [step_headFailed]
  have hcur := h
  obtain ⟨hm, hl, hne, hph, hrun, hok⟩ := h
  obtain ⟨hlt, hTid⟩ := taskIndex_found' ((taskIndex_found_iff _ _).mpr hm)
  refine ⟨fun hr => ?_, fun hr himp hN hib hio target hret hwt => ?_⟩
  · rw [headFailed_repeat s at_ hf hcur hr]
    obtain ⟨hrr, htell⟩ := repeat_spec s at_ (taskIndex s.tasks hf.task).1 (named s hf) hf rfl
    refine ⟨hrr, List.countP_eq_zero.mpr fun e he => ?_, List.countP_eq_zero.mpr fun e he => ?_⟩
    · simp [isAnyStart, htell e he, EffectTell, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
    · simp [isRerunNotice, isNoticeOf, htell e he, EffectTell, EffectNotice]
  · have htg : target = (returnPlace (named s hf) 0).1 :=
      returnsTo_unique hret (returnPlace_spec (named s hf) 0 hok hN).1
    subst htg
    obtain ⟨hPt, hPw, hPi, hPo, hPH, hPc, hPe, hPib, hPio⟩ := prefix_shape s at_ (named s hf) hib hio
    obtain ⟨ct1, tells, hcid, hcat, hcline, hcr, hq, hcap, heq⟩ := headFailed_split s at_ hf hcur hr himp
    rw [heq]
    exact arm_spec s (prefixOf s at_ (named s hf)) (taskIndex s.tasks hf.task).1 (named s hf) ct1 tells
      (returnPlace (named s hf) 0).1 (headFailedWords s.issue (named s hf).id hf) hPt hPw hPi hPo hPH hPc hPe hPib
      hPio (by rw [hTid]) hlt rfl hcid hcat hcline hcr hq hcap hwt

/-- info: 'Workflow.Rows.RerunHeadFailed.rerun_head_failed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerun_head_failed

end Workflow.Rows.RerunHeadFailed
