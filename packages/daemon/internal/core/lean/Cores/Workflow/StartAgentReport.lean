import Cores.Workflow.StartAgentMove
import Cores.Workflow.StartAgentSettle
import Cores.Workflow.TestingFrame

/-!
# At most one live start per agent through a report

`report_keeps`: every path of `report` keeps the per-agent invariant (`AgentInv`).

- A refusal, spent or not, and a repeat change only the applied keys and the effect allocator.
- A late report behind its role's entry (rule 8c, "HANDOFF_STALE_ENTRY") owes the run's entry again only where the
  run's task runs at the run's place and waits for nothing (`freeTaskAt`, LEGION's decision of 2026-12-16 16:31Z), a
  task that is already a live start with its occupant, so the owe starts nothing new (`StartAgentMove.calm_of_owe`).
- A taken report (`C5Reach.report_takenAt`) writes its row, closes the run's owed tasks and keeps its evidence
  (`C5Reach.Pre`, which moves no task), then makes at most one move of its own task (`moveOn_keeps`,
  `returnWork_keeps`, `settleRound_keeps`, or the testing decision, each of whose writes keeps the invariant:
  `testingKeeps`), then settles the attestations (`settleAttestations_keeps`).
-/

namespace Workflow

open AwaitAgentRepeat StartAgent StartAgentStep StartAgentMove

set_option linter.unusedSimpArgs false

namespace StartAgentReport

/-- Keeping a report's attestations writes the evidence, and of the task at `ti` only its joined head and inputs. -/
theorem keepAttestations_keeps (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation)
    (h : AgentInv st.s) : AgentInv (keepAttestations st ti r kept).s := by
  unfold keepAttestations
  simp only [Id.run_bind]
  generalize hX : Id.run (forIn kept st fun a r' =>
    ForInStep.yield { r' with s.evidence := putAttestation r'.s.evidence a }) = X
  have hX' : Fixed st.s X.s := by
    rw [← hX]
    exact C5Reach.forIn_keep (fun q : Stepping => Fixed st.s q.s) (Fixed.refl _) fun _ _ b hb => hb
  have hXk := hX'.keeps h
  split
  · exact hXk
  · refine keeps_alikeAll (X := X.s) (by rfl) (by rfl) (by rfl) (fun _ ho => ho) (alikeAll_set _ _ ?_) hXk
    refine C5Reach.forIn_keep (fun x : Task => Alike (X.s.tasks.getD ti default) x)
      ⟨rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl, rfl⟩⟩ ?_
    intro _ _ b hb
    split
    · exact hb
    · exact hb

theorem fixed_tellLateReview (st : Stepping) (ti : Nat) (entry : Int64) (c : Handoff) (row : Row) :
    Fixed st.s (tellLateReview st ti entry c row).s := by
  unfold tellLateReview
  simp only [Id.run_bind]
  refine C5Reach.forIn_keep (fun q : Stepping => Fixed st.s q.s) (Fixed.refl _) ?_
  intro _ _ b hb
  repeat' split
  all_goals exact hb

/-- What rule 17 does before it moves a task keeps the invariant. -/
theorem pre_keeps {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hp : C5Reach.Pre s t r st)
    (h : AgentInv s) : AgentInv st.s := by
  induction hp with
  | base row hst =>
    subst hst
    unfold takenWith
    rw [closeOwed_eq]
    exact calm_keeps (X := s) (calm_of_tasks (by rfl) (by rfl) (by rfl) (by rfl)
      fun o ho => by exact (List.mem_filter.1 ho).1) h
  | keep ti kept _ ih => exact keepAttestations_keeps _ ti r kept ih
  | merger entry _ ih => exact Fixed.keeps (by exact ⟨rfl, rfl, rfl, rfl, rfl⟩) ih
  | plain f _ _ ih => exact keeps_emit f ih
  | rows rows _ ih => exact Fixed.keeps (by exact ⟨rfl, rfl, rfl, rfl, rfl⟩) ih
  | lateReview ti entry c row _ ih => exact (fixed_tellLateReview _ ti entry c row).keeps ih
  | pullRequest T commit pr _ ih => exact Fixed.keeps (by exact ⟨rfl, rfl, rfl, rfl, rfl⟩) ih
  | ite _ _ iha ihb => split <;> assumption

/-- Each write of the testing decision keeps the invariant: its effects, told marks, pending bounds, evidence and time
of a move write none of what the invariant reads, and its move is `moveOn` or `returnWork` of a task of the list. -/
theorem testingKeeps (st : Stepping) (ti : Nat) : TestingFrame.Keeps (fun q : Stepping => AgentInv q.s) st ti where
  emit := fun _ f _ h => keeps_emit f h
  told := fun _ _ h => Fixed.keeps (by exact ⟨rfl, rfl, rfl, rfl, rfl⟩) h
  bounds := fun _ _ h => Fixed.keeps (by exact ⟨rfl, rfl, rfl, rfl, rfl⟩) h
  evidence := fun q row entry fails _ h => by
    obtain ⟨E, hE⟩ := TestingFrame.settleTesterEvidence_eq q ti row entry fails
    rw [hE]
    exact Fixed.keeps (by exact ⟨rfl, rfl, rfl, rfl, rfl⟩) h
  movedAt := fun _ _ h => Fixed.keeps (by exact ⟨rfl, rfl, rfl, rfl, rfl⟩) h
  moveOn := fun q c n w hq hS _ h =>
    moveOn_keeps q ti c n w (by rw [hq]; exact TestingFrame.standing_lt hS) h
  returnWork := fun q rt c reason n w hq hS _ _ _ h =>
    returnWork_keeps q ti rt c reason n w (by rw [hq]; exact TestingFrame.standing_lt hS) h

/-- Every stepping a taken report reaches before the attestations settle keeps the invariant. -/
theorem reachAt_keeps {s : State} {t : Core.Time} {r : Report} {X : Stepping} (hT : Taken s r)
    (hX : C5Reach.ReachAt s t r X) (h : AgentInv s) : AgentInv X.s := by
  have hlt := (C5Frames.taskIndex_found (OfTask.bools hT.1.1.1).2.1).1
  induction hX with
  | pre hp => exact pre_keeps hp h
  | moveOn c n w hp =>
    exact moveOn_keeps _ _ c n w (by rw [SettleFrame.length_of_ids hp.kept.ids]; exact hlt) (pre_keeps hp h)
  | returnWork c reason n w hp =>
    exact returnWork_keeps _ _ _ c reason n w (by rw [SettleFrame.length_of_ids hp.kept.ids]; exact hlt)
      (pre_keeps hp h)
  | settleRound row before at' c n w hp =>
    exact settleRound_keeps _ _ row before at' c n w (by rw [SettleFrame.length_of_ids hp.kept.ids]; exact hlt)
      (pre_keeps hp h)
  | testing hp =>
    exact TestingFrame.decideTesting_keeps (K := fun q : Stepping => AgentInv q.s) (testingKeeps _ _)
      (pre_keeps hp h) _
  | plain f _ _ ih => exact keeps_emit f ih
  | ite _ _ iha ihb => split <;> assumption

end StartAgentReport

open StartAgentReport

/-- Every report keeps the invariant: its refusals write no task and no occupant, a late report behind its role's
entry owes again only a start already live, and a taken report moves at most its own task, then settles the
attestations. -/
theorem report_keeps (s : State) (at_ : Core.Time) (r : Report) (h : AgentInv s) : AgentInv (report s at_ r).1 := by
  rcases report_cases s r with hc | hc | hc | hc | hc | hc | hc | hc | hc | ⟨hJ, hRL⟩ | hc
  · rw [report_invalidReturnTo hc]; exact keeps_refuse _ _ _ _ h
  · rw [report_noRun hc]
    obtain ⟨code, w, he⟩ :=
      servesNoRun_shape (s := s) (t := at_) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [he]; exact keeps_refuse _ _ _ _ h
  · obtain ⟨w, hw⟩ := report_stale (t := at_) hc
    rw [hw]; exact keeps_refuseSpent _ _ _ _ h
  · obtain ⟨code, w, hw⟩ := report_noTask (t := at_) hc
    rw [hw]; exact keeps_refuseSpent _ _ _ _ h
  · obtain ⟨w, hw⟩ := report_author (t := at_) hc
    rw [hw]; exact keeps_refuse _ _ _ _ h
  · obtain ⟨w, hw⟩ := report_superseded (t := at_) hc
    rw [hw]; exact keeps_refuse _ _ _ _ h
  · obtain ⟨code, w, hw⟩ := report_ahead (t := at_) hc
    rw [hw]; exact keeps_refuse _ _ _ _ h
  · obtain ⟨w, hw⟩ := report_behind (t := at_) hc
    rw [hw]
    apply keeps_refuse
    split
    · rename_i hfree
      split
      · exact keeps_emit _ h
      · exact keeps_owe_free h (runsFree_wait h.2.2 hfree)
    · exact h
  · obtain ⟨w, hw⟩ := report_stalePlace (t := at_) hc
    rw [hw]; exact keeps_refuse _ _ _ _ h
  · rcases report_later (t := at_) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact keeps_refuseSpent _ _ _ _ h
    · rw [hw]; exact keeps_refuse _ _ _ _ h
  · obtain ⟨X, hX, hout⟩ := C5Reach.report_takenAt (t := at_) hc
    rw [hout]
    exact settleAttestations_keeps X (reachAt_keeps hc hX h)

/-- info: 'Workflow.report_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_keeps
/-- info: 'Workflow.StartAgentReport.testingKeeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentReport.testingKeeps

end Workflow
