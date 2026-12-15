import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport

/-!
# Acceptance at 4426a10b6bae: no statement says what a pull request event must do

doc.go rule 17 (lines 532-535): an implementer's completion "where GitHubUnread and it is open at another head than
r.Commit, T is held: notice (pull-request-missing) to Owner, and a pull request event moves it on"; doc.go:663-669: a
PullRequest event that is T's own, at p's Head equal to the row's Commit, "T moves on as a report's move does".
R9's `valid_report_advances` asks that a valid passing report open the next step's task; for a held implementation the
report itself only holds T (`clause_held`, `Stays` with the missing notice), and only the pull request event opens
the next step. No registered statement reads a pull request event's output: `ValidReportAdvances` reads reports, and
the fifteen C5-side statements only bound what the step may emit (`OpenOnce`, `CloseOnlyAtOutcome`,
`MootOnlyAtWithdrawal`) or read other events.

`silentPR` is `Workflow.step` except that a pull request event changes nothing and emits nothing. `satisfies_all`
proves it satisfies `ValidReportAdvances` and all fifteen statements of `AccWf.Transport.AllC5` (every step-function
statement the entry registers). `held_pass_never_moves`: on `Witness.at_ 2`, the implementer's valid pass at head
`h9`, which GitHub's pull request does not hold yet, is held by both steps alike; then the pull request's event at
`h9` moves task `a` on to testing and owes the tester (`owe_task`, `open`) under the copy, and does nothing under
`silentPR`: the valid passing report never opens its next step (L15's stall, through the held path).
-/

namespace AccCoreWf.PullRequestSilent

open Workflow Workflow.Witness

/-- The copy, but a pull request event changes nothing. -/
def silentPR (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventPullRequest then (s, []) else step s e

theorem silent_other {s : State} {e : Event} (h : ¬ e.kind = EventPullRequest) : silentPR s e = step s e := by
  simp only [silentPR, h, ↓reduceIte]

theorem silent_pr {s : State} {e : Event} (h : e.kind = EventPullRequest) : silentPR s e = (s, []) := by
  simp only [silentPR, h, ↓reduceIte]

theorem kinds_ne (k : EventKind) :
    k = EventReport ∨ k = EventWorkPoint ∨ k = EventRestart ∨ k = EventSettleStart ∨ k = EventSettle ∨
      k = EventAwaitAgent ∨ k = EventDelivered → ¬ k = EventPullRequest := by
  intro hk
  rcases hk with h | h | h | h | h | h | h <;> rw [h] <;> decide

theorem satisfies_all : ValidReportAdvances silentPR ∧ AccWf.Transport.AllC5 silentPR := by
  refine ⟨fun s t r => ?_, ?_⟩
  · have heq : silentPR s (NewReport t r) = step s (NewReport t r) :=
      silent_other (kinds_ne _ (Or.inl rfl))
    have hc := valid_report_advances s t r
    unfold ValidReportAdvancesAt at hc ⊢
    rw [heq]
    exact hc
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro s e
    by_cases h : e.kind = EventPullRequest
    · dsimp only
      rw [silent_pr h]
      refine ⟨fun i hi => absurd hi (Nat.not_lt_zero _), fun i hi => absurd hi (Nat.not_lt_zero _),
        fun hk _ => absurd h (kinds_ne _ (Or.inl hk)), fun hk _ => absurd h (kinds_ne _ (Or.inl hk))⟩
    · dsimp only; rw [silent_other h]; exact open_once s e
  · intro s e
    by_cases h : e.kind = EventPullRequest
    · dsimp only; rw [silent_pr h]; intro i hi; exact absurd hi (Nat.not_lt_zero _)
    · dsimp only; rw [silent_other h]; exact resend_opens_nothing s e
  · intro s e f hf
    by_cases h : e.kind = EventPullRequest
    · rw [silent_pr h] at hf; exact absurd hf List.not_mem_nil
    · rw [silent_other h] at hf ⊢; exact close_only_at_outcome s e f hf
  · intro s e f hf
    by_cases h : e.kind = EventPullRequest
    · rw [silent_pr h] at hf; exact absurd hf List.not_mem_nil
    · rw [silent_other h] at hf ⊢; exact moot_only_at_withdrawal s e f hf
  · intro s e hk
    rw [silent_other (kinds_ne _ (Or.inr (Or.inl hk)))]; exact work_point_closes_nothing s e hk
  · intro s e hk
    rw [silent_other (kinds_ne _ (Or.inr (Or.inr (Or.inl hk))))]; exact restart_changes_nothing s e hk
  · intro s e hk ha f hf
    have h1 := silent_other (s := s) (kinds_ne _ (Or.inl hk))
    rw [h1] at ha hf
    rw [silent_other (s := (step s e).1) (kinds_ne _ (Or.inl hk))] at hf
    exact refused_again_opens_nothing s e hk ha f hf
  · intro s e hk f hf
    rw [silent_other (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inl hk)))))] at hf
    exact settle_start_only_ends s e hk f hf
  · intro s e hk g hg hend hpos o ho
    rw [silent_other (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inl hk)))))] at hg ho
    exact settle_start_leaves_nothing_owed s e hk g hg hend hpos o ho
  · intro s e hk
    rw [silent_other (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hk)))))))]
    exact await_agent_opens_one_start s e hk
  · intro s e hk hw
    rw [silent_other (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hk)))))))]
    exact await_agent_held_changes_nothing s e hk hw
  · intro s e hk hid
    rw [silent_other (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hk))))))),
      silent_other (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hk)))))))]
    exact await_agent_again_changes_nothing s e hk hid
  · intro s e hk
    rw [silent_other (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hk))))))]
    exact settle_run_end_owes s e hk
  · intro s e hk
    rw [silent_other (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hk)))))))]
    exact await_agent_holds_start s e hk
  · intro s e hk
    rw [silent_other (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr hk)))))))]
    exact delivered_closes s e hk

/-- The implementer's valid pass at `h9`, a head GitHub's pull request does not hold yet. -/
def implHeld : Report := { implementer with gitHubUnread := true, commit := "h9" }

/-- The state the held implementation leaves. -/
def held : State := (step (at_ 2) (NewReport 200 implHeld)).1

/-- Task `a`'s own pull request, synchronized to `h9`. -/
def synced : Event := NewPullRequest 300
  { task := "a", own := true, tells := false, pullRequest := { held.pullRequest with head := "h9" } }

/-- The pass is valid and held (clause 15's case), both steps hold it alike; then at the pull request's event the copy
moves `a` from implementing (2) to testing (3) and owes the tester, and `silentPR` does nothing. -/
theorem held_pass_never_moves :
    Valid (at_ 2) implHeld ∧ HeldImplementation (at_ 2) implHeld ∧
    silentPR (at_ 2) (NewReport 200 implHeld) = step (at_ 2) (NewReport 200 implHeld) ∧
    (held.tasks.map (·.«at»)) = [2] ∧
    (step held synced).2.map (·.kind) = [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    ((step held synced).1.tasks.map (·.«at»)) = [3] ∧
    silentPR held synced = (held, []) := by
  decide +kernel

/-- info: 'AccCoreWf.PullRequestSilent.satisfies_all' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_all
/--
info: 'AccCoreWf.PullRequestSilent.held_pass_never_moves' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms held_pass_never_moves

end AccCoreWf.PullRequestSilent
