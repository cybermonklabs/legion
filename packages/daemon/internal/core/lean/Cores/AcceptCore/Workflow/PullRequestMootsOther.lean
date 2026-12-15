import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport

/-!
# Acceptance at 4426a10b6bae: a pull request event that changes nothing may moot an owed task

R7: "An obligation is also closed as moot when the event that created it is undone by a named withdrawing event of its
producer ... No other event removes an obligation." doc.go:663: "A PullRequest event p at time t changes nothing where
p is not Own." doc.go:654-657 asks a `join` only of a settle's rejoin, and doc.go:323-327 names what a join carries.

`MootOnlyAtWithdrawal` (`C5.lean:3798-3800`) asks that the event be `Withdrawing` (any pull request event is) and that
the moot be `MootOK`. `StepMootOK`'s entry-superseded arm (`C5.lean:180-184`) accepts as the cause any `join` effect of
the same step whose task is the owed task's (`g.kind = EffectJoin ∧ g.join.task = o.task`): it ties the cause neither
to the event, nor to the owed task's place and role, nor to a join the rule asks. B4's restart was rejected only by
`Withdrawing` excluding a restart and by `RestartChangesNothing`; a pull request event has neither guard, and no
registered statement reads a pull request event's output (`PullRequestSilent.lean`).

`broken` is `Workflow.step` with one change: on `C5Witness.owing (C5Witness.at_ 2) (owedAt 2 Implementer "i")`
(task `a`'s implementer owed by effect 9), a pull request event that is not `a`'s own drops the owed task and emits a
`moot` of its obligation by `entry_superseded` and a `join` of `a` nobody asked. `satisfies_all` proves it satisfies
`ValidReportAdvances` and all fifteen statements of `AccWf.Transport.AllC5`. `differs`: the copy changes nothing at
that event; `broken` withdraws the obligation, and the delivery of effect 9 then closes nothing.
-/

namespace AccCoreWf.PullRequestMootsOther

open Workflow

def s0 : State := C5Witness.owing (C5Witness.at_ 2) (C5Witness.owedAt 2 Implementer "i")

/-- A pull request event that is not task `a`'s own. -/
def e0 : Event := NewPullRequest 300 { task := "a", own := false, tells := false, pullRequest := default }

def moot : Effect :=
  { (default : Effect) with
    kind := EffectMoot
    moot := { kind := ObligationStep, subject := subjectOf "L-7" "a" 2 Implementer 1, episode := 9,
              by_ := Core.EntrySuperseded } }

def join : Effect := { (default : Effect) with kind := EffectJoin, join.task := "a" }

def broken (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then ({ s with owed := [] }, [moot, join]) else step s e

theorem broken_other {s : State} {e : Event} (h : ¬ (s = s0 ∧ e = e0)) : broken s e = step s e := by
  simp only [broken, h, ↓reduceIte]

theorem planted : broken s0 e0 = ({ s0 with owed := [] }, [moot, join]) := by
  simp only [broken, and_self, ↓reduceIte]

theorem broken_kind {s : State} {e : Event} (h : ¬ e.kind = EventPullRequest) : broken s e = step s e :=
  broken_other fun h' => h (by rw [h'.2]; rfl)

theorem kinds_ne (k : EventKind) :
    k = EventReport ∨ k = EventWorkPoint ∨ k = EventRestart ∨ k = EventSettleStart ∨ k = EventSettle ∨
      k = EventAwaitAgent ∨ k = EventDelivered → ¬ k = EventPullRequest := by
  intro hk
  rcases hk with h | h | h | h | h | h | h <;> rw [h] <;> decide

/-- The moot is `MootOK` at the planted input: the owed task's obligation, entry superseded, caused by the `join`. -/
theorem moot_ok : MootOK s0 e0 [moot, join] moot := by
  refine Or.inl ⟨C5Witness.owedAt 2 Implementer "i", Or.inl ?_, ?_, Or.inr (Or.inl ⟨rfl, Or.inl ⟨join, ?_, Or.inr ⟨rfl, rfl⟩⟩⟩)⟩
  all_goals decide +kernel

theorem paired : Paired s0 [moot, join] := by
  simp only [Paired, show expects s0 moot = none by decide]
  exact ⟨by decide, by decide, by decide⟩

theorem satisfies_all : ValidReportAdvances broken ∧ AccWf.Transport.AllC5 broken := by
  refine ⟨fun s t r => ?_, ?_⟩
  · have heq : broken s (NewReport t r) = step s (NewReport t r) := broken_kind (kinds_ne _ (Or.inl rfl))
    have hc := valid_report_advances s t r
    unfold ValidReportAdvancesAt at hc ⊢
    rw [heq]
    exact hc
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro s e
    by_cases h : s = s0 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      dsimp only
      rw [planted]
      exact ⟨paired_next s0 _ paired, paired_prev s0 _ paired, fun hr => absurd hr (by decide),
        fun hr => absurd hr (by decide)⟩
    · dsimp only; rw [broken_other h]; exact open_once s e
  · intro s e
    by_cases h : s = s0 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      dsimp only
      rw [planted]
      intro i hi hk
      have key : ∀ x ∈ [moot, join], ¬ (x.kind = EffectOweTask ∨ x.kind = EffectOweEntry) := by decide
      exact absurd hk (key _ (List.getElem_mem hi))
    · dsimp only; rw [broken_other h]; exact resend_opens_nothing s e
  · intro s e f hf hk
    by_cases h : s = s0 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      rw [planted] at hf
      simp only [List.mem_cons, List.not_mem_nil, or_false] at hf
      rcases hf with rfl | rfl <;> exact absurd hk (by decide)
    · rw [broken_other h] at hf ⊢; exact close_only_at_outcome s e f hf hk
  · intro s e f hf hk
    by_cases h : s = s0 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      rw [planted] at hf ⊢
      simp only [List.mem_cons, List.not_mem_nil, or_false] at hf
      rcases hf with rfl | rfl
      · exact ⟨Or.inr (Or.inl rfl), moot_ok⟩
      · exact absurd hk (by decide)
    · rw [broken_other h] at hf ⊢; exact moot_only_at_withdrawal s e f hf hk
  · intro s e hk
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inl hk)))]; exact work_point_closes_nothing s e hk
  · intro s e hk
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inl hk))))]; exact restart_changes_nothing s e hk
  · intro s e hk ha f hf
    have h1 := broken_kind (s := s) (kinds_ne _ (Or.inl hk))
    rw [h1] at ha hf
    rw [broken_kind (s := (step s e).1) (kinds_ne _ (Or.inl hk))] at hf
    exact refused_again_opens_nothing s e hk ha f hf
  · intro s e hk f hf
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inl hk)))))] at hf
    exact settle_start_only_ends s e hk f hf
  · intro s e hk g hg hend hpos o ho
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inl hk)))))] at hg ho
    exact settle_start_leaves_nothing_owed s e hk g hg hend hpos o ho
  · intro s e hk
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hk)))))))]
    exact await_agent_opens_one_start s e hk
  · intro s e hk hw
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hk)))))))]
    exact await_agent_held_changes_nothing s e hk hw
  · intro s e hk hid
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hk))))))),
      broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hk)))))))]
    exact await_agent_again_changes_nothing s e hk hid
  · intro s e hk
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hk))))))]
    exact settle_run_end_owes s e hk
  · intro s e hk
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hk)))))))]
    exact await_agent_holds_start s e hk
  · intro s e hk
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr hk)))))))]
    exact delivered_closes s e hk

/-- The copy changes nothing at the event (it is not `a`'s own); `broken` moots `a`'s owed obligation and forgets it,
so the delivery of effect 9 then closes nothing, where after the copy it closes the obligation as delivered. -/
theorem differs :
    step s0 e0 = (s0, []) ∧ (broken s0 e0).1.owed = [] ∧ s0.owed ≠ [] ∧
    (step (step s0 e0).1 (NewDelivered 400 9)).2.any (fun f => f.kind == EffectClose) = true ∧
    step (broken s0 e0).1 (NewDelivered 400 9) = ((broken s0 e0).1, []) := by
  decide +kernel

/-- info: 'AccCoreWf.PullRequestMootsOther.moot_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moot_ok
/-- info: 'AccCoreWf.PullRequestMootsOther.satisfies_all' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_all
/-- info: 'AccCoreWf.PullRequestMootsOther.differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms differs

end AccCoreWf.PullRequestMootsOther
