import Cores.ProgressLine.Workflow.ProgressSelfCoveredStep7
import Cores.ProgressLine.Workflow.Progress

namespace ProgressLine
open _root_.Workflow

/-!
# The inductive form of `SelfCovered`: the engine's review writes and every core event (INFRA-6532)

The engine's review handler and its round settle keep the frame where the round of the reviewed task is fresh
(`reviewHandler_frame`, `roundSettle_frame`, over `engineSettleReview_frame`). `step_selfFrame`: every core event keeps
`SelfFrame`, a report under its contracts (`ReportOK`). The engine writes of `Fact.lean` and the act, fact and run
levels are in `ProgressSelfCoveredStep11.lean`.
-/

namespace Workflow

namespace SelfCovStep

open Progress DoneOnly

set_option linter.unusedSimpArgs false

/-! ## The review writes -/

@[simp] theorem seeReview_s (st : Stepping) (v : ReviewFact) :
    (seeReview st v).s = { st.s with movedAt := (seeReview st v).s.movedAt } := by
  unfold _root_.ProgressLine.Workflow.seeReview
  split <;> rfl

theorem settle_frame_of {s : State} {st : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} {y : Stepping} (hF : SelfFrame s) (ht : st.s.tasks = s.tasks) (he : st.s.evidence = s.evidence)
    (ha : st.s.attests = s.attests) (hr : st.s.runs = s.runs) (hti : ti < s.tasks.length) (hfr : RoundFreshAt s ti)
    (hy : engineSettleReview st ti row before said answered = some y) : SelfFrame y.s :=
  engineSettleReview_frame (frame_congr hF ht he ha) (by rw [ht]; exact hti)
    (by unfold RoundFreshAt; rw [ht, he, ha, hr]; exact hfr) y hy

/-- **Engine-write condition (the round's reviewer run is no older than the task's own evidence at its place).** Where
the round's task implements and its attestation reads its place, its own row there is of an earlier join attempt, or of
its join attempt and an entry no later than its reviewer's run. The engine's approval reads the reviewer's run at the
task's walk (`entryRunOn`, `workflow/attestation.go:180`; `workflow/review.go:1066-1070`) and writes the task's own pass
at that run's entry and the task's join attempt (`attestation.go:203-205`), which `record.PutAttestation` stores only
where the row it holds is no newer (`record/attestations.go:282-296`), and the transition moves the task on either way
(`review.go:1775`). [INFERENCE: every own row at a place is a completion's or an approval's of a run at that place, at
its entry and the join attempt then, and a place's run entries and a task's join attempts only grow, so the run
`entryRunOn` reads is no older; not read in the Go.] -/
def RoundFresh (s : State) (task : String) : Prop := RoundFreshAt s (taskIndex s.tasks task).1

/-- **The engine's settle of a task's review round keeps the frame** where its round is fresh. -/
theorem roundSettle_frame (s : State) (at' : Core.Time) (task : String) (before : Round) (said : String)
    (answered : Bool) (hF : SelfFrame s) (hfr : RoundFresh s task) :
    SelfFrame (Progress.roundSettle s at' task before said answered).1 := by
  have hb : (taskIndex s.tasks task).2 = true → (taskIndex s.tasks task).1 < s.tasks.length :=
    SettleFrame.taskIndex_bound
  unfold RoundFresh at hfr
  unfold Progress.roundSettle
  generalize taskIndex s.tasks task = p at hb hfr ⊢
  obtain ⟨ti, found⟩ := p
  dsimp only at hb hfr ⊢
  split
  · exact hF
  · rename_i hfd
    have hti := hb (by simpa using hfd)
    split
    · rename_i st hst
      exact settle_frame_of (st := { s, effects := [], «at» := at' }) hF rfl rfl rfl rfl hti hfr hst
    · exact hF

theorem frame_fst_ite {c : Prop} [Decidable c] {a b : State × List Effect} (ha : SelfFrame a.1)
    (hb : SelfFrame b.1) : SelfFrame (if c then a else b).1 := by
  split
  · exact ha
  · exact hb

/-- The handler's exit after its settle: the settle's state, or, where it errs, the state it read. -/
theorem frame_settleMatch {s : State} {o : Option Stepping} (hF : SelfFrame s)
    (h : ∀ st, o = some st → SelfFrame st.s) :
    SelfFrame (match o with
      | some settled => (settled.s, settled.effects)
      | none => ((s, []) : State × List Effect)).1 := by
  cases o with
  | none => exact hF
  | some st => exact h st rfl

/-- A stepping whose state keeps the tasks, the evidence, the plan and the runs of `s`: what the handler's writes of
rows, linked pull requests and the move time leave. -/
def SameCore (x : Stepping) (s : State) : Prop :=
  x.s.tasks = s.tasks ∧ x.s.evidence = s.evidence ∧ x.s.attests = s.attests ∧ x.s.runs = s.runs

theorem settle_frame_core {s : State} {x : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} {y : Stepping} (hF : SelfFrame s) (hc : SameCore x s) (hti : ti < s.tasks.length)
    (hfr : RoundFreshAt s ti) (hy : engineSettleReview x ti row before said answered = some y) : SelfFrame y.s :=
  settle_frame_of hF hc.1 hc.2.1 hc.2.2.1 hc.2.2.2 hti hfr hy

set_option maxHeartbeats 1000000 in
/-- **The engine's review handler keeps the frame** where the round of the reviewed task is fresh: each exit is the
state it read, a stepping it reached by writes of rows, linked pull requests and the move time (`SameCore`), or the
settle of the round from one (`engineSettleReview_frame`); where that settle errs, the state it read. -/
theorem reviewHandler_frame (s : State) (at' : Core.Time) (v : ReviewFact) (hF : SelfFrame s)
    (hfr : RoundFresh s v.task) : SelfFrame (_root_.ProgressLine.Workflow.reviewHandler s at' v).1 := by
  unfold RoundFresh at hfr
  unfold _root_.ProgressLine.Workflow.reviewHandler
  generalize hx : taskIndex s.tasks v.task = x at hfr
  obtain ⟨ti, found⟩ := x
  dsimp only at hfr
  have hti : found = true → ti < s.tasks.length := by
    intro hf
    have h1 : (taskIndex s.tasks v.task).2 = true := by rw [hx, hf]
    have h2 := SettleFrame.taskIndex_bound h1
    rw [hx] at h2
    exact h2
  generalize hb : ({ s := s, effects := [], «at» := at' } : Stepping) = b
  have hbs : b.s = s := by rw [← hb]
  have hK : SelfFrame b.s := by rw [hbs]; exact hF
  have hSb : SameCore b s := by rw [SameCore, hbs]; exact ⟨rfl, rfl, rfl, rfl⟩
  dsimp only [Id.run, pure, bind]
  have hK2 : SelfFrame (seeReview b v).s := by
    rw [seeReview_s, hbs]
    exact frame_congr hF rfl rfl rfl
  have hSb2 : SameCore (seeReview b v) s := by
    refine ⟨?_, ?_, ?_, ?_⟩ <;> (rw [seeReview_s, hbs])
  generalize seeReview b v = b2 at hK2 hSb2
  generalize s.tasks.getD ti default = t
  generalize rowAt s.rows t.id (rolePlace t Reviewer) Reviewer = row0
  generalize (entryRun s.runs t.id (rolePlace t Reviewer) Reviewer).1 = en
  cases found
  · simp only [Bool.not_false, Bool.true_or, ↓reduceIte]
    exact hF
  · repeat' (first
      | with_reducible refine frame_fst_ite ?_ ?_
      | refine frame_settleMatch hF fun st hst => settle_frame_core hF ?_ (hti rfl) hfr hst)
    all_goals first
      | with_reducible exact hF
      | with_reducible exact hK
      | with_reducible exact hK2
      | exact hSb
      | exact hSb2

/-! ## Every event -/

/-- **Every core event keeps the frame**, a report under its contracts (`ReportOK`). -/
theorem step_selfFrame (s : State) (e : Event) (hF : SelfFrame s) (hR : e.kind = EventReport → ReportOK s e.report) :
    SelfFrame (step s e).1 := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h1)]
    exact report_frame s e.«at» e.report hF (hR (beq_iff_eq.mp h1))
  rw [ite_eq_right_of_eq_false _ _ (eq_false h1)]
  by_cases h2 : (e.kind == EventDelivered) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h2)]; exact delivered_frame s e.effect hF
  rw [ite_eq_right_of_eq_false _ _ (eq_false h2)]
  by_cases h3 : (e.kind == EventPullRequest) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h3)]; exact pullRequestEvent_frame s e.«at» e.pullRequest hF
  rw [ite_eq_right_of_eq_false _ _ (eq_false h3)]
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h4)]; exact agentAvailable_frame s e.«at» e.agentGeneration none hF

  rw [ite_eq_right_of_eq_false _ _ (eq_false h4)]
  by_cases h5 : (e.kind == EventAwaitAgent) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h5)]; exact awaitAgent_frame s e.«at» e.agentStart hF
  rw [ite_eq_right_of_eq_false _ _ (eq_false h5)]
  by_cases h6 : (e.kind == EventSettle) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h6)]; exact settle_frame s e.«at» hF
  rw [ite_eq_right_of_eq_false _ _ (eq_false h6)]
  by_cases h7 : (e.kind == EventSettleStart) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h7)]; exact settleStart_frame s e.«at» e.starting hF
  rw [ite_eq_right_of_eq_false _ _ (eq_false h7)]
  by_cases h8 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h8)]
    exact agentAvailable_frame s e.«at» s.generation (some e.point) hF
  rw [ite_eq_right_of_eq_false _ _ (eq_false h8)]
  exact hF

end SelfCovStep

end Workflow

/-- info: 'ProgressLine.Workflow.SelfCovStep.reviewHandler_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.SelfCovStep.reviewHandler_frame
/-- info: 'ProgressLine.Workflow.SelfCovStep.roundSettle_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.SelfCovStep.roundSettle_frame
/-- info: 'ProgressLine.Workflow.SelfCovStep.step_selfFrame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.SelfCovStep.step_selfFrame

end ProgressLine
