import Cores.Workflow.Rows.HeadFailed

/-!
# The arms of a current `head_failed`, as the copy writes them

`branches` is `headFailed` past its guard, arm by arm (`headFailed_current`); `head_failed_rule` proves
`HeadFailedRule` (`Rows/HeadFailed.lean`) of the copy's `step`. `endOpenRuns_spec` reads the loop that ends each
open run of the task (LEGION, 22:33Z), and `recordDefect_cases` the record of a defect once. The general lemmas
these proofs use stay in `Rows/HeadFailed.lean`, so modules that need only those build without this one.
-/

namespace Workflow.Rows.HeadFailed

open Workflow Workflow.Rows

set_option linter.unusedSimpArgs false

/-! ## The open runs' ends, as the copy writes them -/

/-- The `end_step` that `endOpenRuns` emits for the open run `r`. -/
def runEndEffect (place target : Int64) (r : OpenRun) : Effect := { (default : Effect) with
  kind := EffectEndStep
  step := { (default : StepRecord) with
    task := r.task, place := r.place, role := r.role, claim := r.claim, entry := r.entry,
    result := ResultFailed, returnedTo := if r.place == place then target else 0,
    generation := r.generation } }

/-- The loop of `endOpenRuns` over the open runs `rs`. -/
def endsLoop (id : String) (place target : Int64) : List OpenRun → Stepping → Stepping
  | [], x => x
  | r :: rs, x => endsLoop id place target rs (if r.task == id then (emit x (runEndEffect place target r)).2 else x)

theorem endOpenRuns_eq (st : Stepping) (id : String) (place target : Int64) :
    endOpenRuns st id place target =
      { endsLoop id place target st.s.openRuns st with
        s.openRuns := (endsLoop id place target st.s.openRuns st).s.openRuns.filter (·.task != id) } := by
  unfold endOpenRuns
  simp only [Id.run_bind, Id.run_pure]
  suffices h : ∀ (rs : List OpenRun) (x : Stepping), (forIn rs x (fun r st =>
      if (r.task == id) = true then pure (ForInStep.yield (emit st (runEndEffect place target r)).2)
      else pure (ForInStep.yield st)) : Id Stepping) = endsLoop id place target rs x by
    rw [← h]
    rfl
  intro rs
  induction rs with
  | nil => intro x; rfl
  | cons r rs ih =>
    intro x
    rw [List.forIn_cons]
    simp only [endsLoop]
    split <;> exact ih _

/-- `a` is `b` but for the id of the last effect and the open runs. -/
def SameBut (a b : State) : Prop := { a with lastEffect := 0, openRuns := [] } = { b with lastEffect := 0, openRuns := [] }

theorem endsLoop_spec (id : String) (place target : Int64) : ∀ (rs : List OpenRun) (x : Stepping),
    SameBut (endsLoop id place target rs x).s x.s ∧
    (endsLoop id place target rs x).s.openRuns = x.s.openRuns ∧
    ∃ l, (endsLoop id place target rs x).effects = x.effects ++ l ∧
      l.map (·.step) = (rs.filter (·.task == id)).map (fun r => (runEndEffect place target r).step) ∧
      ∀ e ∈ l, e.kind = EffectEndStep
  | [], x => ⟨rfl, rfl, [], by simp [endsLoop], by simp, by simp⟩
  | r :: rs, x => by
    obtain ⟨h1, h2, l, h3, h4, h5⟩ := endsLoop_spec id place target rs
      (if r.task == id then (emit x (runEndEffect place target r)).2 else x)
    simp only [endsLoop]
    by_cases hr : (r.task == id) = true
    · simp only [hr, ↓reduceIte] at h1 h2 h3 h4 h5 ⊢
      refine ⟨Eq.trans h1 rfl, h2, { runEndEffect place target r with id := x.s.lastEffect + 1 } :: l,
        by rw [h3]; simp [emit], by simp [hr, h4], ?_⟩
      intro e he
      simp only [List.mem_cons] at he
      rcases he with rfl | he
      · rfl
      · exact h5 e he
    · simp only [hr, Bool.false_eq_true, ↓reduceIte] at h1 h2 h3 h4 h5 ⊢
      exact ⟨h1, h2, l, h3, by simp [hr, h4], h5⟩

/-- `endOpenRuns` writes only the open runs, which lose the task's, and the effects, to which it adds one
`end_step` for each open run of the task, in their order. -/
theorem endOpenRuns_spec (st : Stepping) (id : String) (place target : Int64) :
    SameBut (endOpenRuns st id place target).s st.s ∧
    (endOpenRuns st id place target).s.openRuns = st.s.openRuns.filter (·.task != id) ∧
    ∃ l, (endOpenRuns st id place target).effects = st.effects ++ l ∧
      l.map (·.step) = (st.s.openRuns.filter (·.task == id)).map (fun r => (runEndEffect place target r).step) ∧
      ∀ e ∈ l, e.kind = EffectEndStep := by
  obtain ⟨h1, h2, l, h3, h4, h5⟩ := endsLoop_spec id place target st.s.openRuns st
  rw [endOpenRuns_eq]
  exact ⟨h1, by rw [h2], l, h3, h4, h5⟩

theorem endOpenRuns_tasks (st : Stepping) (id : String) (place target : Int64) :
    (endOpenRuns st id place target).s.tasks = st.s.tasks := by
  have h := (endOpenRuns_spec st id place target).1
  unfold SameBut at h
  have h' := congrArg State.tasks h
  exact h'

/-- `endOpenRuns` keeps every count of effects that passes over an `end_step`. -/
theorem endOpenRuns_count (p : Effect → Bool) (hp : ∀ e : Effect, e.kind = EffectEndStep → p e = false)
    (st : Stepping) (id : String) (place target : Int64) :
    count p (endOpenRuns st id place target) = count p st := by
  obtain ⟨-, -, l, h3, -, h5⟩ := endOpenRuns_spec st id place target
  have hl : l.countP p = 0 := List.countP_eq_zero.mpr fun e he => by rw [hp e (h5 e he)]; decide
  simp only [count, h3, List.countP_append, hl, Nat.add_zero]

theorem endOpenRuns_keeps (st : Stepping) (id : String) (place target : Int64) :
    ∀ e ∈ st.effects, e ∈ (endOpenRuns st id place target).effects := by
  obtain ⟨-, -, l, h3, -, -⟩ := endOpenRuns_spec st id place target
  intro e he
  rw [h3]
  exact List.mem_append_left _ he

theorem end_not_defect : ∀ e : Effect, e.kind = EffectEndStep → isDefect e = false := by
  intro e h; simp [isDefect, h, EffectEndStep, EffectRecordDefect]

theorem end_not_start (i : String) : ∀ e : Effect, e.kind = EffectEndStep → isStart i e = false := by
  intro e h; simp [isStart, h, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]

/-! ## The defect, recorded once -/

/-- The `record_defect` of `d`. -/
abbrev defectEffect (d : Defect) : Effect := { (default : Effect) with kind := EffectRecordDefect, defect := d }

/-- `recordDefect`: where `d` waits for its next change, nothing; else its `record_defect`, and `d` waits. -/
theorem recordDefect_cases (st : Stepping) (d : Defect) :
    (d ∈ st.s.openDefects ∧ recordDefect st d = st) ∨
    (d ∉ st.s.openDefects ∧
      recordDefect st d = { (emit st (defectEffect d)).2 with s.openDefects := st.s.openDefects ++ [d] }) := by
  unfold recordDefect
  by_cases h : d ∈ st.s.openDefects
  · exact Or.inl ⟨h, by simp [h]⟩
  · exact Or.inr ⟨h, by simp [h]; rfl⟩

theorem recordDefect_tasks (st : Stepping) (d : Defect) : (recordDefect st d).s.tasks = st.s.tasks := by
  rcases recordDefect_cases st d with ⟨-, h⟩ | ⟨-, h⟩ <;> rw [h] <;> rfl

theorem recordDefect_openRuns (st : Stepping) (d : Defect) : (recordDefect st d).s.openRuns = st.s.openRuns := by
  rcases recordDefect_cases st d with ⟨-, h⟩ | ⟨-, h⟩ <;> rw [h] <;> rfl

theorem recordDefect_outOfWorkflow (st : Stepping) (d : Defect) :
    (recordDefect st d).s.outOfWorkflow = st.s.outOfWorkflow := by
  rcases recordDefect_cases st d with ⟨-, h⟩ | ⟨-, h⟩ <;> rw [h] <;> rfl

theorem recordDefect_count (p : Effect → Bool) (st : Stepping) (d : Defect) :
    count p (recordDefect st d) =
      count p st + (if d ∈ st.s.openDefects then 0 else if p { defectEffect d with id := st.s.lastEffect + 1 } then 1 else 0) := by
  rcases recordDefect_cases st d with ⟨hd, h⟩ | ⟨hd, h⟩
  · rw [h]; simp [hd]
  · rw [h]
    show count p (emit st (defectEffect d)).2 = _
    rw [count_emit]
    simp [hd]

/-! ## The common start -/

theorem mootOwed_openDefects (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.openDefects = st.s.openDefects ∧ (mootOwed st m by_).s.openRuns = st.s.openRuns ∧
      (mootOwed st m by_).s.outOfWorkflow = st.s.outOfWorkflow := by
  unfold mootOwed
  simp only [Id.run_bind]
  split
  all_goals
    exact forIn_inv (β := Stepping × List Owed) _ _ _
      (fun q => q.1.s.openDefects = st.s.openDefects ∧ q.1.s.openRuns = st.s.openRuns ∧
        q.1.s.outOfWorkflow = st.s.outOfWorkflow) ⟨rfl, rfl, rfl⟩
      (fun o q hq => by
        split
        · exact hq
        · exact hq)

theorem forget_openDefects (st : Stepping) (task : String) :
    (forgetRunningAgent st task).s.openDefects = st.s.openDefects ∧
      (forgetRunningAgent st task).s.openRuns = st.s.openRuns ∧
      (forgetRunningAgent st task).s.outOfWorkflow = st.s.outOfWorkflow := by
  unfold forgetRunningAgent
  split
  · exact ⟨rfl, rfl, rfl⟩
  · dsimp only
    split <;> exact ⟨rfl, rfl, rfl⟩

/-- The common start of a current `head_failed` keeps the defects that wait, the open runs and whether the issue
is out of the workflow. -/
theorem prefix_open (s : State) (at_ : Core.Time) (T : Task) :
    (prefixOf s at_ T).s.openDefects = s.openDefects ∧ (prefixOf s at_ T).s.openRuns = s.openRuns ∧
      (prefixOf s at_ T).s.outOfWorkflow = s.outOfWorkflow := by
  obtain ⟨h1, h2, h5⟩ := forget_openDefects (mootOwed { s := s, effects := [], «at» := at_ } (fun o => o.task == T.id)
    Core.EntrySuperseded) T.id
  obtain ⟨h3, h4, h6⟩ := mootOwed_openDefects { s := s, effects := [], «at» := at_ } (fun o => o.task == T.id)
    Core.EntrySuperseded
  exact ⟨h1.trans h3, h2.trans h4, h5.trans h6⟩

/-! ## The arms -/

/-- The arm of `headFailed` for a task that implements, from its count of the round on, as the copy writes
it, so that `headFailed_current` compares like with like. -/
def implCode (st : Stepping) (ti : Nat) (counted : Task) (tells : List Effect) (again : Bool) (id why : String)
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

theorem implCode_eq (st : Stepping) (ti : Nat) (counted : Task) (tells : List Effect) (again : Bool)
    (id why : String) (place target : Int64) :
    implCode st ti counted tells again id why place target =
      let r := endOpenRuns (rerunTail (enter { st with s.tasks := putTask st.s.tasks ti counted } counted true default
        why default) st.effects.length id counted again tells) id place target
      (r.s, r.effects) := by
  unfold implCode rerunTail markFresh tellsLoop
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  generalize enter { st with s.tasks := putTask st.s.tasks ti counted } counted true default why default = E
  generalize rerunTells E.s counted again = R
  obtain ⟨fresh, told⟩ := R
  cases fresh
  · rfl
  · generalize oweFreshFrom E.effects st.effects.length id = r
    obtain ⟨effects, waited, held⟩ := r
    cases waited <;> cases held <;> rfl

/-- What a first return records of the failure (LEGION, 00:01Z): its head and its failing checks. -/
abbrev returnOf (hf : HeadFailed) : HeadReturn := { head := hf.head, failing := hf.failing }

/-- `headFailed` past its guard, at a head that is not the task's last return, branch by branch, as the copy
writes it. -/
def branches (s : State) (at_ : Core.Time) (hf : HeadFailed) : State × List Effect :=
  let ti := (taskIndex s.tasks hf.task).1
  let t := s.tasks.getD ti default
  let why := headFailedWords s.issue t.id hf
  let P := prefixOf s at_ t
  if implements t then
    let target := (returnPlace t 0).1
    let again := target == t.«at»
    let ct := countRound P.s { t with «at» := target, state := TaskRunning, wait := "", pass := t.pass + 1,
                                      passedHead := "", reruns := if again = true then t.reruns + 1 else 0,
                                      lastReturn := returnOf hf }
      (ownPull t) t.«at»
    implCode P ti ct.1 ct.2 again t.id why t.«at» target
  else if (implementationInputs s.tasks t).all (fun id => onMain (taskOf s.tasks id).1) then
    let defectWhy := headFailedDefectWords s.issue t.id hf
    let P1 := recordDefect P { task := t.id, place := t.«at», why := defectWhy }
    let cancelled := { t with state := TaskCancelled, wait := "", passedHead := "", joinedHead := "", joinedInputs := [] }
    let P2 := (emit { P1 with s.tasks := putTask P1.s.tasks ti cancelled } { (default : Effect) with
      kind := EffectCancelTask, defect := { task := t.id, place := t.«at», why := defectWhy } }).2
    let r := endOpenRuns P2 t.id t.«at» 0
    (r.s, r.effects)
  else
    let waiting := { t with state := TaskPassed, wait := "", joinedHead := "", joinedInputs := [],
                            lastReturn := returnOf hf }
    let r := endOpenRuns (returnInputs { P with s.tasks := putTask P.s.tasks ti waiting } (implementationInputs s.tasks t)
      { (default : FailedInput) with task := t.id, place := t.«at» } true default why) t.id t.«at» 0
    (r.s, r.effects)

set_option maxHeartbeats 2000000 in
theorem headFailed_current (s : State) (at_ : Core.Time) (hf : HeadFailed) (h : CurrentHead s hf)
    (hr : (named s hf).lastReturn.head ≠ hf.head) : headFailed s at_ hf = branches s at_ hf := by
  obtain ⟨hm, hl, hne, hph, hrun, hok⟩ := h
  have e1 := (taskIndex_found_iff _ _).mpr hm
  have e3 : (hf.head == "") = false := by simpa using hne
  have e4 : (hf.head != (named s hf).pullHead) = false := by simpa using hph
  have e5 : ((named s hf).state == TaskRunning || (named s hf).state == TaskPassed) = true := by
    rcases hrun with h | h <;> rw [h] <;> decide
  have e6 : ((named s hf).lastReturn.head == hf.head) = false := by simpa using hr
  simp only [named] at e4 e5 e6 hok
  unfold headFailed branches
  simp only [Id.run_bind, id_pure, id_run, id_bind, e1, hl, e3, e4, e5, e6, hok, Bool.not_true, Bool.or_false,
    Bool.false_or, Bool.false_eq_true, ↓reduceIte]
  rfl

theorem branch_impl (s : State) (at_ : Core.Time) (hf : HeadFailed) (hc : Contract s) (h : CurrentHead s hf)
    (himp : implements (named s hf) = true) (hret : ReturnsToStep (named s hf)) :
    let out := branches s at_ hf
    let ti := (taskIndex s.tasks hf.task).1
    let T := named s hf
    let T' := out.1.tasks.getD ti default
    out.1.tasks.length = s.tasks.length ∧ T'.«at» = (returnPlace T 0).1 ∧ T'.pass = T.pass + 1 ∧
      T'.rounds = T.rounds + 1 ∧ 0 < countStarts T.id out.2 ∧ countDefects out.2 = 0 ∧
      ∀ j, j ≠ ti → out.1.tasks.getD j default = s.tasks.getD j default := by
  simp only []
  obtain ⟨hnd, hsteps, hN⟩ := hc
  obtain ⟨hti, hTid⟩ := taskIndex_mem h.1
  have hTmem : named s hf ∈ s.tasks := getD_mem hti
  obtain ⟨hPt, hPd, hPs⟩ := prefixOf_spec s at_ (named s hf)
  generalize hTdef : named s hf = T at himp hret hTmem hPt hPd hPs ⊢
  generalize htidef : (taskIndex s.tasks hf.task).1 = ti at hti hTid ⊢
  have hTti : s.tasks.getD ti default = T := by rw [← hTdef, ← htidef]
  let P := prefixOf s at_ T
  let why := headFailedWords s.issue T.id hf
  let target := (returnPlace T 0).1
  let again := target == T.«at»
  let T1 : Task := { T with «at» := target, state := TaskRunning, wait := "", pass := T.pass + 1, passedHead := "",
                            reruns := if again = true then T.reruns + 1 else 0, lastReturn := returnOf hf }
  let ct := countRound P.s T1 (ownPull T) T.«at»
  obtain ⟨hcid, hcat, hcpass, hcrounds, hcline⟩ := countRound_key P.s T1 (ownPull T) T.«at»
  have hq : Quiet ct.2 := countRound_tells P.s T1 (ownPull T) T.«at»
  let E := enter { P with s.tasks := putTask P.s.tasks ti ct.1 } ct.1 true default why default
  let L := rerunTail E P.effects.length T.id ct.1 again ct.2
  let R := endOpenRuns L T.id T.«at» target
  have hout : branches s at_ hf = (R.s, R.effects) := by
    unfold branches
    simp only [hTti, htidef, himp, ↓reduceIte]
    exact implCode_eq P ti ct.1 ct.2 again T.id why T.«at» target
  rw [hout]
  have hs : stepAt ct.1 ct.1.«at» = stepAt T target := by
    rw [hcat, stepAt_congr hcline]; exact stepAt_congr rfl _
  obtain ⟨ha, hr, hm⟩ := target_phases T (hsteps T hTmem) (hN T hTmem) hret
  have hkk : (taskIndex P.s.tasks ct.1.id).1 = ti := by
    rw [hPt, hcid]; show (taskIndex s.tasks T.id).1 = ti; rw [← hTti, hTid, htidef]
  obtain ⟨hfr, hkey, hdef, hst, -⟩ := enterTail_spec P ti ct.1 T.id ct.2 again default why default hkk
    (by rw [hPt]; exact hti) (by rw [hPt, hcid, hTti]) (by rw [hs]; exact ha) (by rw [hs]; exact hr)
    (by rw [hs]; exact hm) hq
  have hEt : R.s.tasks = L.s.tasks := endOpenRuns_tasks L T.id T.«at» target
  have hEd : defects R = defects L := endOpenRuns_count isDefect end_not_defect L T.id T.«at» target
  have hEs : ∀ i, starts i R = starts i L := fun i => endOpenRuns_count (isStart i) (end_not_start i) L T.id T.«at» target
  have hk : key (R.s.tasks.getD ti default) = key ct.1 := by rw [hEt]; exact hkey
  simp only [key, Prod.mk.injEq] at hk
  rw [hcid] at hst
  refine ⟨?_, hk.2.1.trans hcat, hk.2.2.1.trans hcpass, hk.2.2.2.1.trans hcrounds, ?_, ?_, fun j hj => ?_⟩
  · rw [hEt, hfr.1]; simp only [putTask, List.length_set]; exact congrArg List.length hPt
  · show 0 < starts T.id R
    rw [hEs]; rw [hPs] at hst; exact hst
  · show defects R = 0
    rw [hEd, hdef, hPd]
  · rw [hEt, hfr.2.1 j hj, putTask_getD_ne hj, hPt]

/-- The defect the cancel arm records and names, by the rule's words. -/
abbrev cancelDefect (s : State) (hf : HeadFailed) : Defect :=
  { task := (named s hf).id, place := (named s hf).«at»,
    why := headFailedDefectWords s.issue (named s hf).id hf }

set_option maxHeartbeats 1000000 in
theorem branch_cancel (s : State) (at_ : Core.Time) (hf : HeadFailed) (h : CurrentHead s hf)
    (himp : implements (named s hf) = false)
    (hall : ∀ x ∈ implementationInputs s.tasks (named s hf), OnMain (taskOf s.tasks x).1) :
    let out := branches s at_ hf
    let ti := (taskIndex s.tasks hf.task).1
    let T := named s hf
    let T' := out.1.tasks.getD ti default
    out.1.tasks.length = s.tasks.length ∧
      countDefects out.2 = (if cancelDefect s hf ∈ s.openDefects then 0 else 1) ∧
      T'.state = TaskCancelled ∧ T'.passedHead = "" ∧
      (∃ e ∈ out.2, e.kind = EffectCancelTask ∧ e.defect.task = T.id) ∧ (∀ i, countStarts i out.2 = 0) ∧
      ∀ j, j ≠ ti → out.1.tasks.getD j default = s.tasks.getD j default := by
  simp only []
  obtain ⟨hti, -⟩ := taskIndex_mem h.1
  obtain ⟨hPt, hPd, hPs⟩ := prefixOf_spec s at_ (named s hf)
  have hPo := (prefix_open s at_ (named s hf)).1
  have hallb : ((implementationInputs s.tasks (named s hf)).all fun id => onMain (taskOf s.tasks id).1) = true :=
    List.all_eq_true.mpr hall
  unfold cancelDefect
  generalize hTdef : named s hf = T at himp hallb hPt hPd hPs hPo ⊢
  generalize htidef : (taskIndex s.tasks hf.task).1 = ti at hti ⊢
  have hTti : s.tasks.getD ti default = T := by rw [← hTdef, ← htidef]
  let P := prefixOf s at_ T
  let d : Defect := { task := T.id, place := T.«at», why := headFailedDefectWords s.issue T.id hf }
  let P1 := recordDefect P d
  let cancelled := { T with state := TaskCancelled, wait := "", passedHead := "", joinedHead := "", joinedInputs := [] }
  let ce : Effect := { (default : Effect) with kind := EffectCancelTask, defect := d }
  let P2 := (emit { P1 with s.tasks := putTask P1.s.tasks ti cancelled } ce).2
  let R := endOpenRuns P2 T.id T.«at» 0
  have hout : branches s at_ hf = (R.s, R.effects) := by
    unfold branches
    simp only [hTti, htidef, himp, hallb, Bool.false_eq_true, ↓reduceIte]
    rfl
  rw [hout]
  have hEt : R.s.tasks = P2.s.tasks := endOpenRuns_tasks P2 T.id T.«at» 0
  have hEd : defects R = defects P2 := endOpenRuns_count isDefect end_not_defect P2 T.id T.«at» 0
  have hEs : ∀ i, starts i R = starts i P2 := fun i => endOpenRuns_count (isStart i) (end_not_start i) P2 T.id T.«at» 0
  have hP2t : P2.s.tasks = putTask s.tasks ti cancelled := by
    show putTask P1.s.tasks ti cancelled = _
    rw [recordDefect_tasks]
    show putTask P.s.tasks ti cancelled = _
    rw [hPt]
  refine ⟨?_, ?_, ?_, ?_, ⟨{ ce with id := P1.s.lastEffect + 1 }, endOpenRuns_keeps P2 T.id T.«at» 0 _ ?_, rfl, rfl⟩,
    fun i => ?_, fun j hj => ?_⟩
  · rw [hEt, hP2t]; simp [putTask]
  · show defects R = _
    rw [hEd]
    show count isDefect (emit _ ce).2 = _
    rw [count_emit]
    show count isDefect (recordDefect P d) + _ = _
    rw [recordDefect_count]
    simp only [defects] at hPd
    rw [hPd, hPo]
    by_cases hd : d ∈ s.openDefects
    · have hd' : ({ task := T.id, place := T.«at», why := headFailedDefectWords s.issue T.id hf } : Defect) ∈
          s.openDefects := hd
      simp [hd, hd', isDefect, ce, EffectCancelTask, EffectRecordDefect]
    · have hd' : ({ task := T.id, place := T.«at», why := headFailedDefectWords s.issue T.id hf } : Defect) ∉
          s.openDefects := hd
      simp [hd, hd', isDefect, ce, EffectCancelTask, EffectRecordDefect]
  · rw [hEt, hP2t, putTask_getD_self hti]
  · rw [hEt, hP2t, putTask_getD_self hti]
  · exact List.mem_append_right _ (List.mem_singleton_self _)
  · show starts i R = 0
    rw [hEs]
    show count (isStart i) (emit _ ce).2 = 0
    rw [count_emit]
    show count (isStart i) (recordDefect P d) + _ = 0
    rw [recordDefect_count]
    have := hPs i
    simp only [starts] at this
    rw [this]
    simp [ce, isStart, EffectCancelTask, EffectRecordDefect, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
  · rw [hEt, hP2t, putTask_getD_ne hj]

theorem branch_wait (s : State) (at_ : Core.Time) (hf : HeadFailed) (hc : Contract s) (h : CurrentHead s hf)
    (himp : implements (named s hf) = false)
    (hall : ¬ ∀ x ∈ implementationInputs s.tasks (named s hf), OnMain (taskOf s.tasks x).1) :
    let out := branches s at_ hf
    let ti := (taskIndex s.tasks hf.task).1
    let T := named s hf
    let T' := out.1.tasks.getD ti default
    let inputs := implementationInputs s.tasks T
    out.1.tasks.length = s.tasks.length ∧
      countDefects out.2 = 0 ∧ T'.state = TaskPassed ∧ T'.wait = "" ∧ T'.joinedHead = "" ∧ T'.joinedInputs = [] ∧
        (∀ j < s.tasks.length, j ≠ ti →
          (Goes inputs (s.tasks.getD j default) →
            Returned true (s.tasks.getD j default) (out.1.tasks.getD j default) ∧
            0 < countStarts (s.tasks.getD j default).id out.2) ∧
          (¬ Goes inputs (s.tasks.getD j default) → out.1.tasks.getD j default = s.tasks.getD j default)) ∧
        ∃ x ∈ inputs, ¬ OnMain (taskOf s.tasks x).1 ∧
          (Goes inputs (taskOf s.tasks x).1 ∨
            ((taskOf s.tasks x).1.state ≠ TaskPassed ∧ isDone (taskOf s.tasks x).1 = false)) := by
  simp only []
  have hc' := hc
  obtain ⟨hnd, hsteps, hN⟩ := hc'
  obtain ⟨hti, hTid⟩ := taskIndex_mem h.1
  have hTmem : named s hf ∈ s.tasks := getD_mem hti
  obtain ⟨hPt, hPd, hPs⟩ := prefixOf_spec s at_ (named s hf)
  have hallb : ((implementationInputs s.tasks (named s hf)).all fun id => onMain (taskOf s.tasks id).1) = false := by
    cases hb : ((implementationInputs s.tasks (named s hf)).all fun id => onMain (taskOf s.tasks id).1)
    · rfl
    · exact absurd (fun x hx => List.all_eq_true.mp hb x hx) hall
  obtain ⟨hind, hinm⟩ := implementationInputs_spec s.tasks (named s hf) hnd
  generalize hTdef : named s hf = T at himp hallb hPt hPd hPs hTmem hall hind hinm ⊢
  generalize htidef : (taskIndex s.tasks hf.task).1 = ti at hti hTid ⊢
  have hTti : s.tasks.getD ti default = T := by rw [← hTdef, ← htidef]
  let P := prefixOf s at_ T
  let why := headFailedWords s.issue T.id hf
  let waiting := { T with state := TaskPassed, wait := "", joinedHead := "", joinedInputs := [],
                          lastReturn := returnOf hf }
  let inputs := implementationInputs s.tasks T
  let base : FailedInput := { (default : FailedInput) with task := T.id, place := T.«at» }
  let X : Stepping := { P with s.tasks := putTask P.s.tasks ti waiting }
  let RI := returnInputs X inputs base true default why
  let R := endOpenRuns RI T.id T.«at» 0
  have hout : branches s at_ hf = (R.s, R.effects) := by
    unfold branches
    simp only [hTti, htidef, himp, hallb, Bool.false_eq_true, ↓reduceIte]
    rfl
  rw [hout]
  have hXt : X.s.tasks = putTask s.tasks ti waiting := by show putTask P.s.tasks ti waiting = _; rw [hPt]
  have hXc : Contract X.s := contract_put s hc (u := waiting) hTti rfl rfl hTmem X.s hXt
  have hinX : ∀ id ∈ inputs, id ∈ X.s.tasks.map (·.id) := by
    intro id hid
    rw [hXt, ids_put (by rw [hTti])]
    obtain ⟨u, hu, rfl, -⟩ := hinm id hid
    exact List.mem_map_of_mem hu
  obtain ⟨hlen, hjs, hdef, hge⟩ := returnInputs_spec X inputs base true default why hXc hind hinX
  have hEt : R.s.tasks = RI.s.tasks := endOpenRuns_tasks RI T.id T.«at» 0
  have hEd : defects R = defects RI := endOpenRuns_count isDefect end_not_defect RI T.id T.«at» 0
  have hEs : ∀ i, starts i R = starts i RI := fun i => endOpenRuns_count (isStart i) (end_not_start i) RI T.id T.«at» 0
  have hTnot : T.id ∉ inputs := by
    intro hm
    obtain ⟨u, hu, hue, huimp⟩ := hinm T.id hm
    have h1 := taskOf_getD hnd hu
    have h2 := taskOf_getD hnd hTmem
    rw [hue] at h1
    rw [h1] at h2
    rw [h2] at huimp
    rw [huimp] at himp
    cases himp
  have hXlen : X.s.tasks.length = s.tasks.length := by rw [hXt]; simp [putTask]
  have hXti : X.s.tasks.getD ti default = waiting := by rw [hXt, putTask_getD_self hti]
  have hXj : ∀ j, j ≠ ti → X.s.tasks.getD j default = s.tasks.getD j default := fun j hj => by
    rw [hXt, putTask_getD_ne hj]
  have hXs : ∀ i, starts i X = 0 := fun i => hPs i
  have hT' : R.s.tasks.getD ti default = waiting := by
    rw [hEt, (hjs ti (by rw [hXlen]; exact hti)).2 (fun hg => hTnot (by rw [hXti] at hg; exact hg.1)), hXti]
  have hexists : ∃ x ∈ inputs, ¬ OnMain (taskOf s.tasks x).1 := by
    apply Classical.byContradiction
    intro hn
    apply hall
    intro x hx
    apply Classical.byContradiction
    intro hno
    exact hn ⟨x, hx, hno⟩
  refine ⟨by rw [hEt, hlen, hXlen], ?_, by rw [hT'], by rw [hT'], by rw [hT'], by rw [hT'], fun j hj hne => ?_, ?_⟩
  · show defects R = 0
    rw [hEd, hdef]; exact hPd
  · have hjX := hjs j (by rw [hXlen]; exact hj)
    rw [hXj j hne] at hjX
    refine ⟨fun hg => ?_, fun hg => ?_⟩
    · obtain ⟨hret, hst, -⟩ := hjX.1 hg
      refine ⟨?_, ?_⟩
      · show Returned true (s.tasks.getD j default) (R.s.tasks.getD j default)
        rw [show R.s.tasks = RI.s.tasks from hEt]; exact hret
      · show 0 < starts _ R
        rw [hEs]; rw [hXs] at hst; exact hst
    · show R.s.tasks.getD j default = _
      rw [hEt]; exact hjX.2 hg
  · obtain ⟨x, hx, hno⟩ := hexists
    refine ⟨x, hx, hno, ?_⟩
    obtain ⟨u, hu, hue, huimp⟩ := hinm x hx
    have hxu : (taskOf s.tasks x).1 = u := by rw [← hue]; exact taskOf_getD hnd hu
    rw [hxu] at hno ⊢
    have hlast := (lastImplementation_spec u (hN u hu)).2 huimp
    cases hr : returnable u
    · right
      simp only [OnMain, Bool.not_eq_true] at hno
      unfold returnable at hr
      unfold onMain at hno
      cases hd : isDone u <;> cases hm : merges u <;> simp_all
    · left
      exact ⟨hue ▸ hx, hr, hlast⟩

theorem head_failed_rule : HeadFailedRule step := by
  intro s at_ hf hc
  have hc' := hc
  obtain ⟨hnd, hsteps, hN⟩ := hc'
  simp only [step_headFailed]
  refine ⟨fun h => ?_, fun h => ?_⟩
  · unfold headFailed
    simp only [Id.run_bind, id_pure, id_run, id_bind]
    split
    · rfl
    · rename_i hg
      exfalso
      apply h
      simp only [Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, bne_iff_ne, ne_eq, not_or, Bool.not_eq_false,
        Decidable.not_not] at hg
      obtain ⟨⟨⟨⟨⟨h1, h2⟩, h3⟩, h4⟩, h5⟩, h6⟩ := hg
      exact ⟨(taskIndex_found_iff _ _).mp (by simpa using h1), by simpa using h2, h3, h4, by simpa using h5,
        by simpa using h6⟩
  · intro hr
    rw [headFailed_current s at_ hf h hr]
    exact ⟨fun himp hret => branch_impl s at_ hf hc h himp hret,
      fun himp hall => branch_cancel s at_ hf h himp hall,
      fun himp hall => branch_wait s at_ hf hc h himp hall⟩

/-- info: 'Workflow.Rows.HeadFailed.head_failed_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms head_failed_rule

end Workflow.Rows.HeadFailed
