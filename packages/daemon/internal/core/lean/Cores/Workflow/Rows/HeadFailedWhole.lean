import Cores.Workflow.Rows.HeadFailedArms
import Cores.Workflow.Rows.ChangeGuard

/-!
# Row 1, whole: a failed head, with every field the rule names

Design row 1 of INFRA-3570 and LEGION's rulings (22:33Z, 21:34Z, 00:01Z): a CI or merge failure at task T's current
head (`head_failed`). The rule-2 re-check (`review-model-sol.md`, "Rule 2 re-check"; `Faults/ReviewHeadWholeSol.lean`,
`Faults/ReviewHeadInputFrameSol.lean`) built step functions that met the statement it read while owing an input a
start with the wrong fields, inventing a hold, rewriting a returned input's other fields, or leaving an open run of
entry 0 open. `HeadFailedWhole` states, under the plan's contract (`PlanContract`):

- a stale head changes nothing;
- at a head that is not T's last return (`Task.lastReturn`), a first return:
  - every open run of T in `State.openRuns`, of any entry and generation, ends by an `end_step` naming it (`runEnd`:
    task, place, role, claim, entry, generation, failed, returning to T's target where it is at T's place, else to
    no step); these are the only `end_step`s; the open runs left are the other tasks', so the defect's next change
    may start (`changeMayStart`, with the runner's gate) exactly when no other task has an open run and the issue is
    not out of the workflow;
  - each `owe_task` and `await_agent` is followed at once by the open doc.go words for it (`OpensRight`);
  - a task that implements returns to its first implementation step: running, one counted return, its passed head
    cleared, its run again counted where that step is its own place (rule 4), the return recorded (its head and
    failing checks), every field the return does not name kept; where the agent of its step's claim is busy (`Busy`,
    doc.go 602-604) it waits for the agent, its start is an `await_agent` and a stored wait of it holds that start;
    otherwise it waits for nothing and its start is an `owe_task` with the role's next entry; exactly one start of it
    and none of another task, carrying the spec of the return; no defect; no other task changed;
  - a task implementing nothing whose every input is on main: exactly one `record_defect` `{Task, Place, Why}` where
    that defect does not already wait for its next change (then it waits), none where it does (LEGION, 22:33Z); one
    `cancel_task` naming the same defect; T cancelled with no wait, no passed head and no join, every other field
    kept; no start; no other task changed;
  - otherwise T waits passed with its join cleared and the return recorded, every other field kept; each input whose
    work merges only through T returns to its last implementation step, running, one counted return, its count of
    runs again 0, every other field kept (Needs included); it waits for the agent exactly where that agent is busy as
    its return reads the state; it gains exactly one start, carrying the spec of its return and the failure it
    returns for (`owe.failed`); no other task gains a start or changes; no defect;
- at the head of T's last return, no second return (LEGION, 00:01Z): where the failure names no check the last
  return did not carry, nothing; otherwise those checks (`newly`) join the last return's, nothing else of the state
  changes (no move, no round, no run again, no moot, no run ended), and the effects are exactly one tell, in order, to
  each item of the work (T where it implements, else its inputs that run) that has no undelivered start (no owed
  start, no agent wait): the claim of the step it stands at, that step's role, the task, and the words that name
  `newly`.

`head_failed_whole` proves it of the copy's `step`.
-/

namespace Workflow.Rows.HeadFailed

open Workflow Workflow.Rows Workflow.Rows.ChangeGuard Workflow.Rows.ReturnRule

set_option linter.unusedSimpArgs false

/-- The stepping the return of input `X` reads, in the arm where `T` waits on its inputs: the failure's start
(`T`'s owed starts withdrawn, its running agent forgotten, `T` waiting passed with its join cleared and the return
recorded) after the returns of the inputs `implementationInputs` lists before `X`. The inputs return in that order,
so the busy agents and the next entry of a role an input's return reads are there. -/
def inputStart (s : State) (at_ : Core.Time) (hf : HeadFailed) (X : Task) : Stepping :=
  let T := named s hf
  let P := prefixOf s at_ T
  let waiting := { T with state := TaskPassed, wait := "", joinedHead := "", joinedInputs := [],
                          lastReturn := { head := hf.head, failing := hf.failing } }
  returnInputs { P with s.tasks := putTask P.s.tasks (taskIndex s.tasks hf.task).1 waiting }
    ((implementationInputs s.tasks T).takeWhile (· != X.id))
    { (default : FailedInput) with task := T.id, place := T.«at» } true default (headFailedWords s.issue T.id hf)

/-- Input `X` as its return counts it: at its last implementation step, running, its Pass raised, its runs again 0,
and the review round counted in the stepping its return reads. -/
def inputCounted (s : State) (at_ : Core.Time) (hf : HeadFailed) (X : Task) : Task :=
  let X1 : Task := { X with «at» := lastImplementation X, state := TaskRunning, wait := "", pass := X.pass + 1,
                            reruns := 0 }
  (countRound (inputStart s at_ hf X).s X1 (ownPull X1) X.«at»).1

/-- The effects `es` numbered one after another after the id `last`, as a step numbers what it emits (the same
words as `SettleKeeps.numbered`, whose module the rows do not import). -/
def numbered : Core.EffectID → List Effect → List Effect
  | _, [] => []
  | last, e :: es => { e with id := last + 1 } :: numbered (last + 1) es

/-- The last id `numbered last es` gives. -/
def lastOf : Core.EffectID → List Effect → Core.EffectID
  | last, [] => last
  | last, _ :: es => lastOf (last + 1) es

/-! ## The whole statement -/

/-- Row 1's rule for `head_failed`, whole. -/
def HeadFailedWhole (step : StepFn) : Prop :=
  ∀ (s : State) (at_ : Core.Time) (hf : HeadFailed), PlanContract s →
    let out := step s (NewHeadFailed at_ hf)
    let ti := (taskIndex s.tasks hf.task).1
    let T := named s hf
    let T' := out.1.tasks.getD ti default
    let inputs := implementationInputs s.tasks T
    let target := (returnPlace T 0).1
    let why := headFailedWords s.issue T.id hf
    let defect : Defect := { task := T.id, place := T.«at», why := headFailedDefectWords s.issue T.id hf }
    let base : FailedInput := { (default : FailedInput) with task := T.id, place := T.«at» }
    let returned : HeadReturn := { head := hf.head, failing := hf.failing }
    (¬ CurrentHead s hf → out = (s, [])) ∧
    (CurrentHead s hf → T.lastReturn.head ≠ hf.head →
      endSteps out.2 =
        (s.openRuns.filter (fun r => r.task = T.id)).map (runEnd T.«at» (if implements T = true then target else 0)) ∧
      out.1.openRuns = s.openRuns.filter (fun r => r.task ≠ T.id) ∧
      (changeMayStart out.1 = true ↔ (∀ r ∈ s.openRuns, r.task = T.id) ∧ s.outOfWorkflow = false) ∧
      OpensRight s.issue s.owner out.2 ∧
      out.1.tasks.length = s.tasks.length ∧
      (implements T = true →
        { T' with «at» := T.«at», state := T.state, wait := T.wait, pass := T.pass, passedHead := T.passedHead,
                  rounds := T.rounds, conflictRounds := T.conflictRounds, capTold := T.capTold, reruns := T.reruns,
                  lastReturn := T.lastReturn } = T ∧
        T'.«at» = target ∧ T'.state = TaskRunning ∧ T'.pass = T.pass + 1 ∧ T'.passedHead = "" ∧
        T'.rounds = T.rounds + 1 ∧ T'.reruns = (if target = T.«at» then T.reruns + 1 else 0) ∧
        T'.lastReturn = returned ∧
        (Busy s { T with «at» := target } → T'.wait = WaitAgent ∧
          ∃ e ∈ out.2, isStart T.id e = true ∧ e.kind = EffectAwaitAgent ∧
            ∃ w ∈ out.1.agentWaiters, w.task = T.id ∧ w.episode = e.id ∧ { w.start with fresh := e.owe.fresh } = e.owe) ∧
        (¬ Busy s { T with «at» := target } → T'.wait = "" ∧
          ∃ e ∈ out.2, isStart T.id e = true ∧ e.kind = EffectOweTask ∧
            e.owe.entry = nextEntry s (stepAt T target).1.role ∧ ∀ w ∈ out.1.agentWaiters, w.task ≠ T.id) ∧
        (∀ i, countStarts i out.2 = one T.id i) ∧
        out.2.countP (wrongStart (specOf s { T with «at» := target } default why)) = 0 ∧
        countDefects out.2 = 0 ∧ ∀ j, j ≠ ti → out.1.tasks.getD j default = s.tasks.getD j default) ∧
      (implements T = false → (∀ x ∈ inputs, OnMain (taskOf s.tasks x).1) →
        (out.2.filter (fun e => e.kind = EffectRecordDefect)).map (·.defect) =
          (if defect ∈ s.openDefects then [] else [defect]) ∧
        out.1.openDefects = (if defect ∈ s.openDefects then s.openDefects else s.openDefects ++ [defect]) ∧
        (out.2.filter (fun e => e.kind = EffectCancelTask)).map (·.defect) = [defect] ∧
        T' = { T with state := TaskCancelled, wait := "", passedHead := "", joinedHead := "", joinedInputs := [] } ∧
        (∀ i, countStarts i out.2 = 0) ∧ ∀ j, j ≠ ti → out.1.tasks.getD j default = s.tasks.getD j default) ∧
      (implements T = false → ¬ (∀ x ∈ inputs, OnMain (taskOf s.tasks x).1) →
        countDefects out.2 = 0 ∧
        T' = { T with state := TaskPassed, wait := "", joinedHead := "", joinedInputs := [], lastReturn := returned } ∧
        (∀ i, countStarts i out.2 = if ∃ X ∈ s.tasks, X.id = i ∧ Goes inputs X then 1 else 0) ∧
        (∀ j < s.tasks.length, j ≠ ti →
          (¬ Goes inputs (s.tasks.getD j default) → out.1.tasks.getD j default = s.tasks.getD j default) ∧
          (Goes inputs (s.tasks.getD j default) →
            let X := s.tasks.getD j default
            let X' := out.1.tasks.getD j default
            let R := inputCounted s at_ hf X
            { X' with «at» := X.«at», state := X.state, wait := X.wait, pass := X.pass, reruns := X.reruns,
                      rounds := X.rounds, conflictRounds := X.conflictRounds, capTold := X.capTold } = X ∧
            X'.«at» = lastImplementation X ∧ X'.state = TaskRunning ∧ X'.pass = X.pass + 1 ∧ X'.reruns = 0 ∧
            X'.rounds = X.rounds + 1 ∧
            (Busy (inputStart s at_ hf X).s R → X'.wait = WaitAgent ∧
              ∃ e ∈ out.2, isStart X.id e = true ∧ e.kind = EffectAwaitAgent ∧
                goodStart (specOf (inputStart s at_ hf X).s R default why) e = true ∧
                e.owe.failed = { base with input := X.id, head := X.passedHead } ∧
                ∃ w ∈ out.1.agentWaiters, w.task = X.id ∧ w.episode = e.id) ∧
            (¬ Busy (inputStart s at_ hf X).s R → X'.wait = "" ∧
              ∃ e ∈ out.2, isStart X.id e = true ∧ e.kind = EffectOweTask ∧
                goodStart (specOf (inputStart s at_ hf X).s R default why) e = true ∧
                e.owe.failed = { base with input := X.id, head := X.passedHead }))) ∧
        ∃ x ∈ inputs, ¬ OnMain (taskOf s.tasks x).1 ∧
          (Goes inputs (taskOf s.tasks x).1 ∨
            ((taskOf s.tasks x).1.state ≠ TaskPassed ∧ isDone (taskOf s.tasks x).1 = false)))) ∧
    (CurrentHead s hf → T.lastReturn.head = hf.head →
      let newly := hf.failing.filter (fun c => c ∉ T.lastReturn.failing)
      let work : List Task := if implements T = true then [T] else
        (inputs.map (fun x => (taskOf s.tasks x).1)).filter (fun u => u.state = TaskRunning)
      let tells := (work.filter (fun u => (∀ o ∈ s.owed, o.task ≠ u.id) ∧ ∀ w ∈ s.agentWaiters, w.task ≠ u.id)).map
        (fun u => ({ (default : Effect) with
                     kind := EffectTell
                     tell := { claim := claimOf s u u.«at», role := (stepAt u u.«at»).1.role, task := u.id,
                               why := headFailedMoreWords s.issue T.id hf.head newly } } : Effect))
      (newly = [] → out = (s, [])) ∧
      (newly ≠ [] →
        out.1 = { s with tasks := s.tasks.set ti { T with lastReturn := { T.lastReturn with
                                                     failing := T.lastReturn.failing ++ newly } },
                         lastEffect := lastOf s.lastEffect tells } ∧
        out.2 = numbered s.lastEffect tells))

/-- Where `l` holds one start of `id`, every start of `id` in `l` is that one. -/
theorem start_unique' {l : List Effect} {id : String} (h1 : l.countP (isStart id) = 1) {x y : Effect} (hx : x ∈ l)
    (hpx : isStart id x = true) (hy : y ∈ l) (hpy : isStart id y = true) : x = y := by
  rw [List.countP_eq_length_filter] at h1
  obtain ⟨z, hz⟩ := List.length_eq_one_iff.mp h1
  have hxm : x ∈ l.filter (isStart id) := List.mem_filter.mpr ⟨hx, hpx⟩
  have hym : y ∈ l.filter (isStart id) := List.mem_filter.mpr ⟨hy, hpy⟩
  rw [hz, List.mem_singleton] at hxm hym
  rw [hxm, hym]

/-! ## The arm where the task waits on its inputs -/

theorem wait_exact (s : State) (at_ : Core.Time) (hf : HeadFailed) (hc : Contract s) (h : CurrentHead s hf)
    (himp : implements (named s hf) = false)
    (hall : ¬ ∀ x ∈ implementationInputs s.tasks (named s hf), OnMain (taskOf s.tasks x).1) :
    let out := branches s at_ hf
    let T := named s hf
    let inputs := implementationInputs s.tasks T
    let why := headFailedWords s.issue T.id hf
    let base : FailedInput := { (default : FailedInput) with task := T.id, place := T.«at» }
    out.1.tasks.getD (taskIndex s.tasks hf.task).1 default =
      { T with state := TaskPassed, wait := "", joinedHead := "", joinedInputs := [],
               lastReturn := { head := hf.head, failing := hf.failing } } ∧
    (∀ i, countStarts i out.2 = if ∃ X ∈ s.tasks, X.id = i ∧ Goes inputs X then 1 else 0) ∧
    ∀ j < s.tasks.length, j ≠ (taskIndex s.tasks hf.task).1 → Goes inputs (s.tasks.getD j default) →
      let X := s.tasks.getD j default
      let X' := out.1.tasks.getD j default
      let R := inputCounted s at_ hf X
      { X' with «at» := X.«at», state := X.state, wait := X.wait, pass := X.pass, reruns := X.reruns,
                rounds := X.rounds, conflictRounds := X.conflictRounds, capTold := X.capTold } = X ∧
      X'.«at» = lastImplementation X ∧ X'.state = TaskRunning ∧ X'.pass = X.pass + 1 ∧ X'.reruns = 0 ∧
      X'.rounds = X.rounds + 1 ∧
      (Busy (inputStart s at_ hf X).s R → X'.wait = WaitAgent ∧
        ∃ e ∈ out.2, isStart X.id e = true ∧ e.kind = EffectAwaitAgent ∧
          goodStart (specOf (inputStart s at_ hf X).s R default why) e = true ∧
          e.owe.failed = { base with input := X.id, head := X.passedHead } ∧
          ∃ w ∈ out.1.agentWaiters, w.task = X.id ∧ w.episode = e.id) ∧
      (¬ Busy (inputStart s at_ hf X).s R → X'.wait = "" ∧
        ∃ e ∈ out.2, isStart X.id e = true ∧ e.kind = EffectOweTask ∧
          goodStart (specOf (inputStart s at_ hf X).s R default why) e = true ∧
          e.owe.failed = { base with input := X.id, head := X.passedHead }) := by
  simp only []
  have hc' := hc
  obtain ⟨hnd, hsteps, hN⟩ := hc'
  obtain ⟨hti, hTid⟩ := taskIndex_mem h.1
  have hTmem : named s hf ∈ s.tasks := getD_mem hti
  obtain ⟨hPt, -, hPs⟩ := prefixOf_spec s at_ (named s hf)
  have hallb : ((implementationInputs s.tasks (named s hf)).all fun id => onMain (taskOf s.tasks id).1) = false := by
    cases hb : ((implementationInputs s.tasks (named s hf)).all fun id => onMain (taskOf s.tasks id).1)
    · rfl
    · exact absurd (fun x hx => List.all_eq_true.mp hb x hx) hall
  obtain ⟨hind, hinm⟩ := implementationInputs_spec s.tasks (named s hf) hnd
  unfold inputCounted inputStart
  generalize hTdef : named s hf = T at himp hallb hPt hPs hTmem hall hind hinm ⊢
  generalize htidef : (taskIndex s.tasks hf.task).1 = ti at hti hTid ⊢
  have hTti : s.tasks.getD ti default = T := by rw [← hTdef, ← htidef]
  let P := prefixOf s at_ T
  let why := headFailedWords s.issue T.id hf
  let waiting := { T with state := TaskPassed, wait := "", joinedHead := "", joinedInputs := [],
                          lastReturn := returnOf hf }
  let inputs := implementationInputs s.tasks T
  let base : FailedInput := { (default : FailedInput) with task := T.id, place := T.«at» }
  let X0 : Stepping := { P with s.tasks := putTask P.s.tasks ti waiting }
  let RI := returnInputs X0 inputs base true default why
  let R := endOpenRuns RI T.id T.«at» 0
  have hout : branches s at_ hf = (R.s, R.effects) := by
    unfold branches
    simp only [hTti, htidef, himp, hallb, Bool.false_eq_true, ↓reduceIte]
    rfl
  rw [hout]
  have hXt : X0.s.tasks = putTask s.tasks ti waiting := by show putTask P.s.tasks ti waiting = _; rw [hPt]
  have hXc : Contract X0.s := contract_put s hc (u := waiting) hTti rfl rfl hTmem X0.s hXt
  have hinX : ∀ id ∈ inputs, id ∈ X0.s.tasks.map (·.id) := by
    intro id hid
    rw [hXt, ids_put (by rw [hTti])]
    obtain ⟨u, hu, rfl, -⟩ := hinm id hid
    exact List.mem_map_of_mem hu
  obtain ⟨hlen, hnone, hjs⟩ := returnInputs_exact X0 inputs base true default why hXc hind hinX
  have hRt : R.s.tasks = RI.s.tasks := endOpenRuns_tasks RI T.id T.«at» 0
  have hRs : ∀ i, starts i R = starts i RI := fun i => endOpenRuns_count (isStart i) (end_not_start i) RI T.id T.«at» 0
  have hRe : ∀ x ∈ RI.effects, x ∈ R.effects := endOpenRuns_keeps RI T.id T.«at» 0
  have hX0s : ∀ i, starts i X0 = 0 := fun i => hPs i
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
  have hXlen : X0.s.tasks.length = s.tasks.length := by rw [hXt]; simp [putTask]
  have hRw : R.s.agentWaiters = RI.s.agentWaiters := endOpenRuns_waiters RI T.id T.«at» 0
  have hXti : X0.s.tasks.getD ti default = waiting := by rw [hXt, putTask_getD_self hti]
  have hXj : ∀ j, j ≠ ti → X0.s.tasks.getD j default = s.tasks.getD j default := fun j hj => by
    rw [hXt, putTask_getD_ne hj]
  have hjX : ∀ j < s.tasks.length, X0.s.tasks.getD j default = s.tasks.getD j default ∨ j = ti := by
    intro j _
    by_cases hj : j = ti
    · exact Or.inr hj
    · exact Or.inl (hXj j hj)
  refine ⟨?_, fun i => ?_, fun j hj hne hg => ?_⟩
  · have hT0 := (hjs ti (by rw [hXlen]; exact hti)).1
    rw [hXti] at hT0
    rw [hRt, (hT0 (fun hg => hTnot hg.1)).1]
  · show starts i R = _
    rw [hRs]
    by_cases hi : i ∈ X0.s.tasks.map (·.id)
    · obtain ⟨k, hk, hki⟩ : ∃ k < X0.s.tasks.length, (X0.s.tasks.getD k default).id = i := by
        obtain ⟨u, hu, rfl⟩ := List.mem_map.mp hi
        obtain ⟨k, hk, rfl⟩ := List.mem_iff_getElem.mp hu
        exact ⟨k, hk, by simp [List.getD_eq_getElem?_getD, hk]⟩
      have hkr := hjs k hk
      by_cases hk0 : k = ti
      · subst hk0
        rw [hXti] at hki
        have h1 := (hkr.1 (fun hg => hTnot (by rw [hXti] at hg; exact hg.1))).2
        rw [hXti] at h1
        rw [← hki, h1, hX0s]
        rw [ite_eq_right]
        rintro ⟨X, hX, hXid, hXg⟩
        exact hTnot (hXid ▸ hXg.1)
      · rw [hXj k hk0] at hki hkr
        have hks : k < s.tasks.length := by rw [← hXlen]; exact hk
        have hex : (∃ X ∈ s.tasks, X.id = i ∧ Goes inputs X) ↔ Goes inputs (s.tasks.getD k default) := by
          constructor
          · rintro ⟨X, hX, hXid, hXg⟩
            obtain ⟨m, hm, rfl⟩ := List.mem_iff_getElem.mp hX
            have hmk : m = k := by
              have h1 := taskIndex_nodup hnd hm
              have h2 := taskIndex_nodup hnd hks
              have hgm : s.tasks.getD m default = s.tasks[m] := by simp [List.getD_eq_getElem?_getD, hm]
              rw [hgm, hXid, ← hki] at h1
              exact h1.symm.trans h2
            subst hmk
            have hgm : s.tasks.getD m default = s.tasks[m] := by simp [List.getD_eq_getElem?_getD, hm]
            rw [hgm]
            exact hXg
          · intro hg
            exact ⟨s.tasks.getD k default, getD_mem hks, hki, hg⟩
        by_cases hg : Goes inputs (s.tasks.getD k default)
        · rw [ite_eq_left (hex.mpr hg), ← hki, (hkr.2 hg).1, hX0s]
        · rw [ite_eq_right (fun h => hg (hex.mp h)), ← hki, (hkr.1 hg).2, hX0s]
    · rw [hnone i hi, hX0s, ite_eq_right]
      rintro ⟨X, hX, hXid, -⟩
      apply hi
      rw [hXt, ids_put (by rw [hTti])]
      exact hXid ▸ List.mem_map_of_mem hX
  · have hjr := hjs j (by rw [hXlen]; exact hj)
    rw [hXj j hne] at hjr
    simp only [] at hjr ⊢
    generalize hX : s.tasks.getD j default = X at hjr hg ⊢
    generalize hb : returnInputs X0 (inputs.takeWhile (· != X.id)) base true default why = b at hjr ⊢
    obtain ⟨hs1, hBz, hNz, ⟨e, he, hek, het, hgs, hef⟩, hB5, hN6⟩ := hjr.2 hg
    simp only [Bool.true_or, ↓reduceIte] at hBz hNz hgs hB5 hN6
    let X1 : Task := { X with «at» := lastImplementation X, state := TaskRunning, wait := "", pass := X.pass + 1,
                              reruns := 0 }
    have hRk := countRound_key b.s X1 (ownPull X1) X.«at»
    have hst : isStart X.id e = true := by
      unfold isStart
      rcases hek with hk | hk <;> simp [hk, het]
    have h1 : RI.effects.countP (isStart X.id) = 1 := by
      have h0 := hX0s X.id
      simp only [starts, count] at hs1 h0
      rw [hs1, h0]
    by_cases hbz : Busy b.s (countRound b.s X1 (ownPull X1) X.«at»).1
    · obtain ⟨e', o, pre, post, hef', hk', ht', -, w, hw, hwt, hwe, -⟩ := hB5 hbz
      have he' : e' ∈ RI.effects := by rw [hef']; simp
      have hst' : isStart X.id e' = true := by unfold isStart; simp [hk', ht']
      have heq : e = e' := start_unique' h1 he hst he' hst'
      have hk : e.kind = EffectAwaitAgent := by rw [heq]; exact hk'
      have hwR : w ∈ R.s.agentWaiters := by rw [hRw]; exact hw
      have hwe' : w.episode = e.id := by rw [heq]; exact hwe
      rw [hRt, hBz hbz]
      exact ⟨rfl, rfl, rfl, rfl, rfl, hRk.2.2.2.1, fun _ => ⟨rfl, e, hRe e he, hst, hk, hgs, hef, w, hwR, hwt, hwe'⟩,
        fun h => absurd hbz h⟩
    · obtain ⟨e', o, pre, post, hef', hk', ht', -, -⟩ := hN6 hbz
      have he' : e' ∈ RI.effects := by rw [hef']; simp
      have hst' : isStart X.id e' = true := by unfold isStart; simp [hk', ht']
      have heq : e = e' := start_unique' h1 he hst he' hst'
      have hk : e.kind = EffectOweTask := by rw [heq]; exact hk'
      rw [hRt, hNz hbz]
      exact ⟨rfl, rfl, rfl, rfl, rfl, hRk.2.2.2.1, fun h => absurd h hbz, fun _ => ⟨rfl, e, hRe e he, hst, hk, hgs, hef⟩⟩


/-! ## The repeat (LEGION, 00:01Z) -/

/-- The tell the copy's repeat emits to the work item `u`. -/
def repeatTell (s : State) (more : String) (u : Task) : Effect :=
  { (default : Effect) with
    kind := EffectTell
    tell := { claim := claimOf s u u.«at», role := (stepAt u u.«at»).1.role, task := u.id, why := more } }

/-- The repeat's loop over the work: one tell, numbered, to each item with no undelivered start. -/
theorem forIn_tells (more : String) (f : String → Stepping → Id (ForInStep Stepping))
    (s0 : State) (tasks' : List Task) (at_ : Core.Time)
    (hf : ∀ id (x : Stepping), f id x = ForInStep.yield (if (!undelivered x.s id) = true then
      (emit x (repeatTell x.s more (taskOf x.s.tasks id).1)).2 else x)) :
    ∀ (ids : List String) (L : Core.EffectID) (acc : List Effect),
      forIn (m := Id) ids ({ s := { s0 with tasks := tasks', lastEffect := L }, effects := acc, «at» := at_ } : Stepping) f =
        ({ s := { s0 with tasks := tasks', lastEffect := lastOf L ((ids.filter (fun id => !undelivered s0 id)).map
              (fun id => repeatTell s0 more (taskOf tasks' id).1)) },
           effects := acc ++ numbered L ((ids.filter (fun id => !undelivered s0 id)).map
              (fun id => repeatTell s0 more (taskOf tasks' id).1)),
           «at» := at_ } : Stepping)
  | [], L, acc => by
    simp only [List.forIn_nil, List.filter_nil, List.map_nil, numbered, lastOf, List.append_nil]
    rfl
  | id :: ids, L, acc => by
    rw [List.forIn_cons, hf]
    by_cases hu : (!undelivered s0 id) = true
    · have h := forIn_tells more f s0 tasks' at_ hf ids (L + 1)
        (acc ++ [{ repeatTell s0 more (taskOf tasks' id).1 with id := L + 1 }])
      have hu' : (!undelivered ({ s0 with tasks := tasks', lastEffect := L } : State) id) = true := hu
      simp only [hu', ↓reduceIte]
      show forIn (m := Id) ids
        ({ s := { s0 with tasks := tasks', lastEffect := L + 1 },
           effects := acc ++ [{ repeatTell s0 more (taskOf tasks' id).1 with id := L + 1 }], «at» := at_ } : Stepping) f = _
      rw [h]
      simp [hu, numbered, lastOf]
    · have hu2 : (!undelivered s0 id) = false := by simpa using hu
      have h := forIn_tells more f s0 tasks' at_ hf ids L acc
      have hu' : (!undelivered ({ s0 with tasks := tasks', lastEffect := L } : State) id) = false := hu2
      simp only [hu', Bool.false_eq_true, ↓reduceIte]
      show forIn (m := Id) ids ({ s := { s0 with tasks := tasks', lastEffect := L }, effects := acc, «at» := at_ } : Stepping) f = _
      rw [h]
      simp [hu2]

/-- The copy's `newly`. -/
def newlyOf (t : Task) (hf : HeadFailed) : List String := hf.failing.filter (fun c => !t.lastReturn.failing.contains c)

/-- The task with the newly failing checks joined to its last return. -/
def bumped (t : Task) (hf : HeadFailed) : Task :=
  { t with lastReturn := { t.lastReturn with failing := t.lastReturn.failing ++ newlyOf t hf } }

/-- The tells the copy's repeat emits, before numbering. -/
def repeatTells (s : State) (ti : Nat) (t : Task) (hf : HeadFailed) : List Effect :=
  ((if implements (bumped t hf) = true then [(bumped t hf).id] else
      (implementationInputs s.tasks (bumped t hf)).filter (fun id => (taskOf s.tasks id).1.state == TaskRunning)).filter
    (fun id => !undelivered s id)).map
    (fun id => repeatTell s (headFailedMoreWords s.issue (bumped t hf).id hf.head (newlyOf t hf))
      (taskOf (putTask s.tasks ti (bumped t hf)) id).1)

theorem repeat_empty (s : State) (at_ : Core.Time) (ti : Nat) (t : Task) (hf : HeadFailed)
    (hn : newlyOf t hf = []) : repeatHeadFailed s at_ ti t hf = (s, []) := by
  unfold repeatHeadFailed
  simp only [Id.run_bind, Id.run_pure]
  have hn' : (List.filter (fun c => !t.lastReturn.failing.contains c) hf.failing).isEmpty = true := by
    rw [show List.filter (fun c => !t.lastReturn.failing.contains c) hf.failing = newlyOf t hf from rfl, hn]; rfl
  rw [ite_eq_left hn']
  rfl

theorem repeat_told (s : State) (at_ : Core.Time) (ti : Nat) (t : Task) (hf : HeadFailed)
    (hn : newlyOf t hf ≠ []) : repeatHeadFailed s at_ ti t hf =
      ({ s with tasks := putTask s.tasks ti (bumped t hf), lastEffect := lastOf s.lastEffect (repeatTells s ti t hf) },
       numbered s.lastEffect (repeatTells s ti t hf)) := by
  unfold repeatHeadFailed
  simp only [Id.run_bind, Id.run_pure]
  have hn' : (List.filter (fun c => !t.lastReturn.failing.contains c) hf.failing).isEmpty = false := by
    rw [show List.filter (fun c => !t.lastReturn.failing.contains c) hf.failing = newlyOf t hf from rfl]
    cases h : newlyOf t hf with
    | nil => exact absurd h hn
    | cons _ _ => rfl
  rw [ite_eq_right (by rw [hn']; decide)]
  rw [forIn_tells (headFailedMoreWords s.issue t.id hf.head (newlyOf t hf))]
  · rfl
  · intro id x
    split <;> rfl


/-- At a current head that is the task's last return, `headFailed` is the repeat. -/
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
  simp only [Id.run_bind, Id.run_pure, e1, hl, e3, e4, e5, e6, hok, Bool.not_true, Bool.or_false,
    Bool.false_or, Bool.false_eq_true, ↓reduceIte]

theorem undelivered_not (s : State) (id : String) :
    (!undelivered s id) = decide ((∀ o ∈ s.owed, o.task ≠ id) ∧ ∀ w ∈ s.agentWaiters, w.task ≠ id) := by
  rw [Bool.eq_iff_iff]
  simp [undelivered]

theorem newly_eq (t : Task) (hf : HeadFailed) :
    hf.failing.filter (fun c => decide (c ∉ t.lastReturn.failing)) = newlyOf t hf := by
  unfold newlyOf
  exact List.filter_congr (fun c _ => by simp)

theorem mem_put_of_ne {l : List Task} {i : Nat} {v u : Task} (hu : u ∈ l) (hne : u.id ≠ (l.getD i default).id) :
    u ∈ putTask l i v := by
  obtain ⟨m, hm, rfl⟩ := List.mem_iff_getElem.mp hu
  have hmi : m ≠ i := by
    rintro rfl
    apply hne
    simp [List.getD_eq_getElem?_getD, hm]
  exact List.mem_iff_getElem.mpr ⟨m, by simpa [putTask] using hm, by simp [putTask, List.getElem_set_ne (Ne.symm hmi)]⟩

/-- The repeat, in the rule's words (LEGION, 00:01Z). -/
theorem repeat_whole (s : State) (at_ : Core.Time) (hf : HeadFailed) (hc : Contract s) (h : CurrentHead s hf)
    (hr : (named s hf).lastReturn.head = hf.head) :
    let out := step s (NewHeadFailed at_ hf)
    let ti := (taskIndex s.tasks hf.task).1
    let T := named s hf
    let inputs := implementationInputs s.tasks T
    let newly := hf.failing.filter (fun c => c ∉ T.lastReturn.failing)
    let work : List Task := if implements T = true then [T] else
      (inputs.map (fun x => (taskOf s.tasks x).1)).filter (fun u => u.state = TaskRunning)
    let tells := (work.filter (fun u => (∀ o ∈ s.owed, o.task ≠ u.id) ∧ ∀ w ∈ s.agentWaiters, w.task ≠ u.id)).map
      (fun u => ({ (default : Effect) with
                   kind := EffectTell
                   tell := { claim := claimOf s u u.«at», role := (stepAt u u.«at»).1.role, task := u.id,
                             why := headFailedMoreWords s.issue T.id hf.head newly } } : Effect))
    (newly = [] → out = (s, [])) ∧
    (newly ≠ [] →
      out.1 = { s with tasks := s.tasks.set ti { T with lastReturn := { T.lastReturn with
                                                   failing := T.lastReturn.failing ++ newly } },
                       lastEffect := lastOf s.lastEffect tells } ∧
      out.2 = numbered s.lastEffect tells) := by
  simp only [step_headFailed]
  obtain ⟨hnd, -, -⟩ := hc
  obtain ⟨hti, -⟩ := taskIndex_mem h.1
  rw [headFailed_repeat s at_ hf h hr, newly_eq]
  obtain ⟨hind, hinm⟩ := implementationInputs_spec s.tasks (named s hf) hnd
  have hTmem : named s hf ∈ s.tasks := getD_mem hti
  generalize hTdef : named s hf = T at hTmem hind hinm ⊢
  generalize htidef : (taskIndex s.tasks hf.task).1 = ti at hti ⊢
  have hTti : s.tasks.getD ti default = T := by rw [← hTdef, ← htidef]
  refine ⟨fun hn => repeat_empty s at_ ti T hf hn, fun hn => ?_⟩
  rw [repeat_told s at_ ti T hf hn]
  let L' := putTask s.tasks ti (bumped T hf)
  have hndL : (L'.map (·.id)).Nodup := by
    rw [ids_put (by rw [hTti]; rfl)]
    exact hnd
  have hbL : (taskOf L' T.id).1 = bumped T hf := by
    have hg : L'.getD ti default = bumped T hf := putTask_getD_self hti
    have hm : bumped T hf ∈ L' := by
      rw [← hg]
      exact getD_mem (by simpa [L', putTask] using hti)
    exact taskOf_getD hndL hm
  have hput : ∀ x ∈ implementationInputs s.tasks T, x ≠ T.id →
      (taskOf L' x).1 = (taskOf s.tasks x).1 ∧ (taskOf s.tasks x).1.id = x := by
    intro x hx hne
    obtain ⟨u, hu, hux, -⟩ := hinm x hx
    subst hux
    have hu' : u ∈ L' := mem_put_of_ne hu (by rw [hTti]; exact hne)
    rw [taskOf_getD hndL hu', taskOf_getD hnd hu]
    exact ⟨rfl, rfl⟩
  have htells : repeatTells s ti T hf =
      ((if implements T = true then [T] else
        ((implementationInputs s.tasks T).map (fun x => (taskOf s.tasks x).1)).filter
          (fun u => decide (u.state = TaskRunning))).filter
        (fun u => decide ((∀ o ∈ s.owed, o.task ≠ u.id) ∧ ∀ w ∈ s.agentWaiters, w.task ≠ u.id))).map
      (fun u => ({ (default : Effect) with
                   kind := EffectTell
                   tell := { claim := claimOf s u u.«at», role := (stepAt u u.«at»).1.role, task := u.id,
                             why := headFailedMoreWords s.issue T.id hf.head (newlyOf T hf) } } : Effect)) := by
    unfold repeatTells
    have himpb : implements (bumped T hf) = implements T := rfl
    have hinb : implementationInputs s.tasks (bumped T hf) = implementationInputs s.tasks T := rfl
    rw [himpb, hinb]
    by_cases himp : implements T = true
    · simp only [himp, ↓reduceIte, List.filter_cons, List.filter_nil]
      rw [show (bumped T hf).id = T.id from rfl, ← undelivered_not]
      cases hu : undelivered s T.id
      · simp only [Bool.not_false, ↓reduceIte, List.map_cons, List.map_nil]
        show [repeatTell s _ (taskOf L' T.id).1] = _
        rw [hbL]
        rfl
      · simp
    · simp only [himp, Bool.false_eq_true, ↓reduceIte]
      have hTnot : T.id ∉ implementationInputs s.tasks T := by
        intro hm
        obtain ⟨u, hu, hue, huimp⟩ := hinm T.id hm
        have h1 := taskOf_getD hnd hu
        have h2 := taskOf_getD hnd hTmem
        rw [hue] at h1
        rw [h1] at h2
        rw [h2] at huimp
        exact himp huimp
      simp only [List.filter_map, List.map_map]
      have hq : (implementationInputs s.tasks T).filter ((fun u : Task => decide (u.state = TaskRunning)) ∘
          (fun x => (taskOf s.tasks x).1)) =
          (implementationInputs s.tasks T).filter (fun id => (taskOf s.tasks id).1.state == TaskRunning) :=
        List.filter_congr (fun x _ => Bool.eq_iff_iff.mpr (by simp only [Function.comp, decide_eq_true_iff, beq_iff_eq]))
      rw [hq]
      have hp : ∀ M : List String, (∀ x ∈ M, x ∈ implementationInputs s.tasks T) →
          M.filter ((fun u : Task => decide ((∀ o ∈ s.owed, o.task ≠ u.id) ∧ ∀ w ∈ s.agentWaiters, w.task ≠ u.id)) ∘
            (fun x => (taskOf s.tasks x).1)) = M.filter (fun id => !undelivered s id) := by
        intro M hM
        refine List.filter_congr (fun x hx => ?_)
        have hx' := hM x hx
        have hne : x ≠ T.id := fun he => hTnot (he ▸ hx')
        simp only [Function.comp, (hput x hx' hne).2, undelivered_not]
      rw [hp _ (fun x hx => (List.mem_filter.mp hx).1)]
      refine List.map_congr_left (fun x hx => ?_)
      have hx' : x ∈ implementationInputs s.tasks T := (List.mem_filter.mp (List.mem_filter.mp hx).1).1
      have hne : x ≠ T.id := fun he => hTnot (he ▸ hx')
      show repeatTell s _ (taskOf L' x).1 = _
      rw [(hput x hx' hne).1]
      rfl
  rw [htells]
  exact ⟨rfl, rfl⟩

/-! ## The proof -/

theorem head_failed_whole : HeadFailedWhole step := by
  intro s at_ hf hc
  have hold := head_failed_rule s at_ hf hc.1
  simp only [step_headFailed] at hold ⊢
  refine ⟨hold.1, fun h hr => ?_, fun h hr => ?_⟩
  · rw [headFailed_current s at_ hf h hr]
    obtain ⟨hends, hruns, hwf⟩ := branches_ends s at_ hf
    have hguard : changeMayStart (branches s at_ hf).1 = true ↔
        (∀ r ∈ s.openRuns, r.task = (named s hf).id) ∧ s.outOfWorkflow = false := by
      rw [changeMayStart_rule, hruns, hwf, List.filter_eq_nil_iff]
      simp
    have hret : implements (named s hf) = true → ReturnsToStep (named s hf) := by
      intro himp
      obtain ⟨⟨hnd, hsteps, hN⟩, hfirst⟩ := hc
      obtain ⟨hti, -⟩ := taskIndex_mem h.1
      have hTmem := getD_mem hti
      exact returnsToStep_of_contract _ (hsteps _ hTmem) (hfirst _ hTmem) himp (hN _ hTmem) h.2.2.2.2.2
    have hlen : (branches s at_ hf).1.tasks.length = s.tasks.length := by
      by_cases himp : implements (named s hf) = true
      · exact (branch_impl s at_ hf hc.1 h himp (hret himp)).1
      · have himp' : implements (named s hf) = false := by simpa using himp
        by_cases hall : ∀ x ∈ implementationInputs s.tasks (named s hf), OnMain (taskOf s.tasks x).1
        · exact (branch_cancel s at_ hf h himp' hall).1
        · exact (branch_wait s at_ hf hc.1 h himp' hall).1
    refine ⟨hends, hruns, hguard, branches_opens s at_ hf, hlen, fun himp => ?_, fun himp hall => ?_,
      fun himp hall => ?_⟩
    · obtain ⟨-, -, -, -, -, hd, hfr⟩ := branch_impl s at_ hf hc.1 h himp (hret himp)
      obtain ⟨f1, f2, f3, f4, f5, f6, f7, f8, hb, hnb⟩ := impl_exact s at_ hf hc h himp
      obtain ⟨hs, hw⟩ := impl_start s at_ hf hc h himp
      exact ⟨f1, f2, f3, f4, f5, f6, f7, f8, hb, hnb, hs, hw, hd, hfr⟩
    · obtain ⟨-, -, -, -, -, hs, hfr⟩ := branch_cancel s at_ hf h himp hall
      obtain ⟨hde, hod, hce, hT⟩ := cancel_exact s at_ hf h himp hall
      exact ⟨hde, hod, hce, hT, hs, hfr⟩
    · obtain ⟨-, hd, -, -, -, -, hjs, hex⟩ := branch_wait s at_ hf hc.1 h himp hall
      obtain ⟨hT, hcount, hin⟩ := wait_exact s at_ hf hc.1 h himp hall
      exact ⟨hd, hT, hcount, fun j hj hne => ⟨(hjs j hj hne).2, hin j hj hne⟩, hex⟩
  · have := repeat_whole s at_ hf hc.1 h hr
    simp only [step_headFailed] at this
    exact this

/-- info: 'Workflow.Rows.HeadFailed.head_failed_whole' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms head_failed_whole

end Workflow.Rows.HeadFailed
