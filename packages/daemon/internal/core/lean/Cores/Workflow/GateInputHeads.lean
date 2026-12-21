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
  simp only [SettleFrame.passRecorded, Id.run, pure, bind]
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


end Workflow.GateInputHeads
