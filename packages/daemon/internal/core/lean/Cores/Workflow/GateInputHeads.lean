import Cores.Workflow.ProofsSettle

namespace Workflow.GateInputHeads

/-- An ordinary accepted implementation records its completing row's commit, not another
step's head. The completion route checks that commit before taking the report. -/
theorem implementation_pass_records_commit (st : Stepping) (i : Nat)
    (attests : st.s.attests = true)
    (place : isStepPlace (st.s.tasks.getD i default) (st.s.tasks.getD i default).«at» = true)
    (last : (st.s.tasks.getD i default).«at» = lastImplementation (st.s.tasks.getD i default))
    (fresh : (st.s.tasks.getD i default).wait ≠ WaitAttestation)
    (phase : (stepAt (st.s.tasks.getD i default) (st.s.tasks.getD i default).«at»).1.phase ≠ Reviewing)
    (head : (rowAt st.s.rows (st.s.tasks.getD i default).id (st.s.tasks.getD i default).«at»
      (stepAt (st.s.tasks.getD i default) (st.s.tasks.getD i default).«at»).1.role).commit ≠ "") :
    (SettleFrame.passRecorded st i).1.passedHead = (rowAt st.s.rows (st.s.tasks.getD i default).id
      (st.s.tasks.getD i default).«at» (stepAt (st.s.tasks.getD i default) (st.s.tasks.getD i default).«at»).1.role).commit := by
  simp only [SettleFrame.passRecorded, Id.run, pure]
  have mayRecord := bne_iff_ne.mpr fresh
  have notReview := beq_eq_false_iff_ne.mpr phase
  have notEmpty := beq_eq_false_iff_ne.mpr head
  have lastImpl := beq_iff_eq.mpr last
  simp only [attests, place, mayRecord, lastImpl, notReview, notEmpty, Bool.true_and, Bool.true_or,
    Bool.false_and, Bool.false_eq_true, ↓reduceIte]

/-- After an implementing task has passed its last implementation, a later pass records a
joined head, if any, without replacing the head of its implementation. -/
theorem later_pass_keeps_implementation_head (st : Stepping) (i : Nat)
    (impl : implements (st.s.tasks.getD i default) = true)
    (later : (st.s.tasks.getD i default).«at» ≠ lastImplementation (st.s.tasks.getD i default)) :
    (SettleFrame.passRecorded st i).1.passedHead = (st.s.tasks.getD i default).passedHead := by
  unfold SettleFrame.passRecorded
  dsimp only [Id.run, pure, bind]
  split
  · simp only [beq_eq_false_iff_ne.mpr later, impl, Bool.not_true, Bool.or_false, Bool.false_eq_true, ↓reduceIte,
      apply_ite Prod.fst, apply_ite Task.passedHead, ite_self]
  · rfl

/-- The held implementation has a head on any of the three on-main routes, once the
loader supplies the real heads for those routes. -/
theorem held_main_head_nonempty {t : Task} {pr : PullRequest}
    (onMainOrMerged : (onMain t || mergedToMain pr) = true)
    (prHead : mergedToMain pr = true → pr.head ≠ "")
    (own : onMainByOwnPullRequest t = true → t.pullHead ≠ "")
    (ancestry : t.passedHeadOnMain = true → t.passedHead ≠ "") : mainHead t pr ≠ "" := by
  unfold mainHead
  split
  · exact prHead ‹mergedToMain pr = true›
  · rename_i notMerged
    split
    · exact own ‹onMainByOwnPullRequest t = true›
    · rename_i notOwn
      apply ancestry
      simp only [onMain, Bool.or_eq_true] at onMainOrMerged
      rcases onMainOrMerged with (hown | hAncestry) | hMerged
      · exact False.elim (notOwn hown)
      · exact hAncestry
      · exact False.elim (notMerged hMerged)
/-- An actual gate input loaded without a passed head is not covered by a report.
This is independent of a no-work task's separate finish or join behavior. -/
theorem loaded_empty_head_not_covered {s : State} {t a : Task} {p : Int64} {id : String}
    (actual : reads s.tasks t.id id = true)
    (legacy : (taskOf s.tasks id).1.passedHead = "") :
    gateInputCovered s t a p id = false := by
  unfold gateInputCovered
  simp [actual, legacy]

/-! ## The passed head of an implementing task, from its record on

In the core's step functions a task's passed head is written by `passAttested`'s record (its first part,
`SettleFrame.passRecorded`) and by `applyOnMain`, the on-main end of a hold: a search for `passedHead :=` in
`Cores/Workflow/*.lean` finds no other step function (`ReviewHandler.engineMoveOn` is the engine's review handler, an
`EngineWrite`). The lemmas below read each writer through the function `Step` runs, and `HeadRecorded` closes the
writers under the writes that keep the head. Their premises come from the completion route, the plan's check and the
loader (Go citations at 76a830c8):

* `commit`: the route takes a completion of an implementer, a merger, or a role of the deployment or of the issue's
  plan (the stored run's role) only with a commit (`api/handoff.go:378-380`);
* `phase`: no step of the type implementation follows the implementer's, and a plan names the implementer once
  (`plan/validate_steps.go:88-96, 131`), so a task's last implementing step is the implementer's, not a review;
* `prHead`, `own`, `ancestry`: the on-main head is the merged pull request's head, the head of the task's own pull
  request where that merged to main (the loader reads it from the pull request's row,
  `corerun/workflowcore/load.go:283`), or a stored passed head the loader read on main; the loader now leaves
  `passedHeadOnMain` false (`core/workflow/held.go:107-108`).

`HeadRecorded` starts at a record, not at a loaded state. A task loaded with an empty passed head, as
`ProgressStalls.headsUnrecorded_stalls` plants, has no record (`empty_head_unrecorded`), and the gate covers no such
input (`loaded_empty_head_not_covered`). The engine's writes are outside the relation: `EngineWrite.engineMove`
(`Fact.lean`) writes any task with the same id and line, its passed head included, and `EngineWrite.unlisted` writes any
state, so no frame over `EngineWrite` keeps a recorded head. -/

/-- `finishAttested`'s change of a task, if any, keeps its passed head. -/
theorem doneOrSame_passedHead {x y : Task} (h : SettleFrame.DoneOrSame x y) : y.passedHead = x.passedHead := by
  rcases h with rfl | ⟨_, rfl⟩ <;> rfl

/-- The wait for an attestation keeps the passed head of the task it puts to wait. -/
theorem waitAttestation_passedHead (st : Stepping) (j : Nat) (hj : j < st.s.tasks.length) :
    ((waitAttestation st j).s.tasks.getD j default).passedHead = (st.s.tasks.getD j default).passedHead := by
  unfold waitAttestation
  dsimp only
  split
  · simp only [putTask, SettleFrame.forgetRunningAgent_tasks, SettleFrame.mootOwed_tasks,
      SettleFrame.getD_set_self hj] <;> rfl
  · rfl

/-- `passAttested`'s second part, the merge's gate, leaves the task at `j` with the passed head of the task `t` it is
given, where its wait changed or `t` is the task at `j`. -/
theorem passGate_passedHead (st : Stepping) (j : Nat) (ls : Bool) (t : Task) (ch : Bool)
    (hj : j < st.s.tasks.length) (kept : ch = true ∨ t = st.s.tasks.getD j default) :
    ((SettleFrame.passGate st j ls t ch).2.s.tasks.getD j default).passedHead = t.passedHead := by
  rw [SettleFrame.passGate_eq]
  have hA : ({ st with s.tasks := putTask st.s.tasks j t } : Stepping).s.tasks.getD j default = t :=
    SettleFrame.getD_set_self hj
  have hW := SettleFrame.whole_mergeAttested { st with s.tasks := putTask st.s.tasks j t } j
  have hl : j < (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.length := by
    rw [hW.1.length]; simpa [putTask] using hj
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j t } j = R at hW hl ⊢
  have hMj : SettleFrame.DoneOrSame t (R.2.s.tasks.getD j default) := by rw [← hA]; exact hW.2 j
  have hR := doneOrSame_passedHead hMj
  split
  · split
    · exact (waitAttestation_passedHead R.2 j hl).trans hR
    · split
      · simp only [putTask, SettleFrame.getD_set_self hl]
        exact hR
      · exact hR
  · split
    · simp only [putTask, SettleFrame.getD_set_self hj] <;> rfl
    · rename_i hc
      rcases kept with h | h
      · exact absurd h hc
      · subst h
        rfl

/-- `passRecorded` changes the wait it reports, or gives the task back as it was. -/
theorem passRecorded_unchanged_or (st : Stepping) (i : Nat) :
    (SettleFrame.passRecorded st i).2 = true ∨ (SettleFrame.passRecorded st i).1 = st.s.tasks.getD i default := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · repeat' split
    all_goals exact Or.inl rfl
  · exact Or.inr rfl

/-- The passed head `passAttested` leaves on its task is the one its record wrote (`SettleFrame.passRecorded`). -/
theorem passAttested_passedHead (st : Stepping) (i : Nat) (hi : i < st.s.tasks.length) :
    ((passAttested st i).2.s.tasks.getD i default).passedHead = (SettleFrame.passRecorded st i).1.passedHead := by
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq]
  exact passGate_passedHead st i _ _ _ hi (passRecorded_unchanged_or st i)

/-- `passAttested`'s guard on its record, as `SettleFrame.passRecorded` reads it. -/
def recordGuard (st : Stepping) (i : Nat) : Bool :=
  st.s.attests && isStepPlace (st.s.tasks.getD i default) (st.s.tasks.getD i default).«at» &&
    (st.s.tasks.getD i default).wait != WaitAttestation &&
    ((st.s.tasks.getD i default).«at» == lastImplementation (st.s.tasks.getD i default) ||
      (isStepPlace (st.s.tasks.getD i default) (st.s.tasks.getD i default).«at» &&
        !isStepPlace (st.s.tasks.getD i default) ((st.s.tasks.getD i default).«at» + 1)))

/-- A pass whose guard is false records nothing: `passRecorded` gives the task back as it was. -/
theorem passRecorded_unguarded (st : Stepping) (i : Nat) (unguarded : recordGuard st i = false) :
    (SettleFrame.passRecorded st i).1 = st.s.tasks.getD i default := by
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · rename_i guard
    exact absurd (unguarded.symm.trans guard) Bool.false_ne_true
  · rfl

/-- `applyOnMain` leaves its task with the head it is given, whatever its move recorded. -/
theorem applyOnMain_passedHead (st : Stepping) (time : Core.Time) (ti : Nat) (carried : Handoff) (ended : Notice)
    (worked : StepRecord) (head : String) (hi : ti < st.s.tasks.length) (ids : (st.s.tasks.map (·.id)).Nodup) :
    ((applyOnMain st time ti carried ended worked head).s.tasks.getD ti default).passedHead = head := by
  have hl : ti < (moveOn { st with s.movedAt := time } ti carried ended worked).s.tasks.length := by
    rw [(SettleFrame.moveOn_frame { st with s.movedAt := time } ti carried ended worked hi ids).1.1.length]
    exact hi
  unfold applyOnMain
  first
    | exact congrArg Task.passedHead (SettleFrame.getD_set_self hl)
    | (simp only [putTask, SettleFrame.getD_set_self hl] <;> rfl)

/-- The on-main end of a hold, at the head `mainHead` names, under the guard `pullRequestEvent` takes it on
(`onMainOrMerged`) and the heads the loader supplies, leaves its task with a passed head. -/
theorem applyOnMain_head_nonempty (st : Stepping) (time : Core.Time) (ti : Nat) (carried : Handoff) (ended : Notice)
    (worked : StepRecord) (pr : PullRequest) (hi : ti < st.s.tasks.length) (ids : (st.s.tasks.map (·.id)).Nodup)
    (onMainOrMerged : (onMain (st.s.tasks.getD ti default) || mergedToMain pr) = true)
    (prHead : mergedToMain pr = true → pr.head ≠ "")
    (own : onMainByOwnPullRequest (st.s.tasks.getD ti default) = true → (st.s.tasks.getD ti default).pullHead ≠ "")
    (ancestry : (st.s.tasks.getD ti default).passedHeadOnMain = true → (st.s.tasks.getD ti default).passedHead ≠ "") :
    ((applyOnMain st time ti carried ended worked (mainHead (st.s.tasks.getD ti default) pr)).s.tasks.getD ti
      default).passedHead ≠ "" := by
  rw [applyOnMain_passedHead st time ti carried ended worked _ hi ids]
  exact held_main_head_nonempty onMainOrMerged prHead own ancestry

/-- A task whose passed head a write of the core recorded, and whose every write since kept that head or recorded
another. Each constructor but `kept` is one writer as `Step` runs it, with the premises the route, the plan's check
and the loader give it (the section's note); `kept` is any write that leaves the passed head as it was. -/
inductive HeadRecorded : Task → Prop
  /-- `passAttested`'s record at the task's last implementation, of a completion the route took with a commit. -/
  | record (st : Stepping) (i : Nat) (hi : i < st.s.tasks.length)
      (attests : st.s.attests = true)
      (place : isStepPlace (st.s.tasks.getD i default) (st.s.tasks.getD i default).«at» = true)
      (last : (st.s.tasks.getD i default).«at» = lastImplementation (st.s.tasks.getD i default))
      (fresh : (st.s.tasks.getD i default).wait ≠ WaitAttestation)
      (phase : (stepAt (st.s.tasks.getD i default) (st.s.tasks.getD i default).«at»).1.phase ≠ Reviewing)
      (commit : (rowAt st.s.rows (st.s.tasks.getD i default).id (st.s.tasks.getD i default).«at»
        (stepAt (st.s.tasks.getD i default) (st.s.tasks.getD i default).«at»).1.role).commit ≠ "") :
      HeadRecorded ((passAttested st i).2.s.tasks.getD i default)
  /-- `applyOnMain`, the on-main end of a hold, under `pullRequestEvent`'s guard and the loader's heads. -/
  | onMainHold (st : Stepping) (time : Core.Time) (ti : Nat) (carried : Handoff) (ended : Notice)
      (worked : StepRecord) (pr : PullRequest) (hi : ti < st.s.tasks.length) (ids : (st.s.tasks.map (·.id)).Nodup)
      (onMainOrMerged : (onMain (st.s.tasks.getD ti default) || mergedToMain pr) = true)
      (prHead : mergedToMain pr = true → pr.head ≠ "")
      (own : onMainByOwnPullRequest (st.s.tasks.getD ti default) = true → (st.s.tasks.getD ti default).pullHead ≠ "")
      (ancestry : (st.s.tasks.getD ti default).passedHeadOnMain = true →
        (st.s.tasks.getD ti default).passedHead ≠ "") :
      HeadRecorded
        ((applyOnMain st time ti carried ended worked (mainHead (st.s.tasks.getD ti default) pr)).s.tasks.getD ti
          default)
  /-- `passAttested` on a recorded implementing task past its last implementation. -/
  | later (st : Stepping) (i : Nat) (hi : i < st.s.tasks.length)
      (prior : HeadRecorded (st.s.tasks.getD i default))
      (impl : implements (st.s.tasks.getD i default) = true)
      (past : (st.s.tasks.getD i default).«at» ≠ lastImplementation (st.s.tasks.getD i default)) :
      HeadRecorded ((passAttested st i).2.s.tasks.getD i default)
  /-- `passAttested` on a recorded task whose guard on the record is false. -/
  | unrecorded (st : Stepping) (i : Nat) (hi : i < st.s.tasks.length)
      (prior : HeadRecorded (st.s.tasks.getD i default))
      (unguarded : recordGuard st i = false) :
      HeadRecorded ((passAttested st i).2.s.tasks.getD i default)
  /-- A write that leaves a recorded task's passed head as it was. -/
  | kept (u u' : Task) (prior : HeadRecorded u) (same : u'.passedHead = u.passedHead) : HeadRecorded u'

/-- A recorded task has a passed head. -/
theorem HeadRecorded.nonempty {t : Task} (h : HeadRecorded t) : t.passedHead ≠ "" := by
  induction h with
  | record st i hi attests place last fresh phase commit =>
    rw [passAttested_passedHead st i hi,
      implementation_pass_records_commit st i attests place last fresh phase commit]
    exact commit
  | onMainHold st time ti carried ended worked pr hi ids onMainOrMerged prHead own ancestry =>
    exact applyOnMain_head_nonempty st time ti carried ended worked pr hi ids onMainOrMerged prHead own ancestry
  | later st i hi _ impl past ih =>
    rw [passAttested_passedHead st i hi, later_pass_keeps_implementation_head st i impl past]
    exact ih
  | unrecorded st i hi _ unguarded ih =>
    rw [passAttested_passedHead st i hi, passRecorded_unguarded st i unguarded]
    exact ih
  | kept _ _ _ same ih =>
    rw [same]
    exact ih

/-- A task with an empty passed head, as a legacy load gives, has no record. -/
theorem empty_head_unrecorded {t : Task} (empty : t.passedHead = "") : ¬ HeadRecorded t :=
  fun h => h.nonempty empty


end Workflow.GateInputHeads
