import Cores.Workflow.C5Starts
import Cores.Workflow.ApprovalBool
import Cores.Workflow.RoundRules

/-!
# A review decides the members of the round alone, and only members wait on GitHub

The rule sheet's W2: "Where that pull request is in the round, it also decides each other member of the round at the
same head". The round is the engine's: the task's own pull request and each linked one that merges in it, a linked
draft not (`mergesInRound`, LEGION 2026-12-17 23:05Z), as `reviewRound` reads it. The engine's `decideEach` shares a
review's head only where the reviewed pull request is in the round (`workflow/review.go:1203-1207` at 3e5132c7), and
its `mergeStateOwed` owes no read of GitHub's merge state for a linked pull request outside the round (`:2097`). Before
INFRA-6532's commit H the copy's `decideEach`, the approval `reviewOn` starts after it, and `roundWaits` read every open
pull request at the head, a linked draft among them (CoreDeletions' gap 8).

- `OutsiderDecidesItself` (`decideEach_outsider`): a review of a linked draft decides that draft alone: it writes no
  row, and no other linked pull request.
- `NoOutsiderDecided` (`decideEach_no_outsider`): no review decides a linked draft but the draft's own review.
- `DraftReviewApprovesNothing` (`reviewOn_draft_approves_nothing`): a review of a linked draft leaves the task's own
  pull request, its approval among its fields, as it was (R13 v117: the approval starts at a review that decides the
  round).
- `DraftsWaitNothing` (`roundWaits_drafts`): two states whose linked pull requests differ only where both hold a draft
  (`RoundRules.DraftsOnly`) wait on GitHub alike.

`Witnesses/RoundMembers.lean` reads them on the step; `Faults/SharesOutsideRound.lean` and
`Faults/WaitsOutsideRound.lean` plant the old readings.
-/

namespace Workflow.RoundMembers

open Workflow RoundRules

/-- A writer of a review's decision on the pull requests of the round, of `decideEach`'s shape: the stepping, the task,
the review, its decision, whether the review is of the task's own pull request, the index of the linked one it is of
and whether it is of a linked one, and the run of the review step. -/
abbrev Decide := Stepping → Task → Review → ReviewDecision → Bool → Nat → Bool → Run → Stepping

/-- W2 over a writer of a review's decision: a review of a linked pull request outside the round (`mergesInRound`, a
draft) decides that pull request alone: it writes no row, and no other linked pull request. -/
def OutsiderDecidesItself (dec : Decide) : Prop :=
  ∀ st t rv d li entry, mergesInRound (st.s.linked.getD li default) false = false →
    (dec st t rv d false li true entry).s.rows = st.s.rows ∧
      ∀ i, i ≠ li → (dec st t rv d false li true entry).s.linked.getD i default = st.s.linked.getD i default

/-- W2 over a writer of a review's decision: it decides "each other member of the round", so no review writes the
decision of a linked pull request outside the round (`mergesInRound`, a draft) but a review of that pull request. -/
def NoOutsiderDecided (dec : Decide) : Prop :=
  ∀ st t rv d own li linked entry i, (linked = true → i ≠ li) →
    mergesInRound (st.s.linked.getD i default) false = false →
    (dec st t rv d own li linked entry).s.linked.getD i default = st.s.linked.getD i default

/-- R13 v117 with W2 over a review event: the approval of the task's own pull request starts at a review that decides
the round, so a review of a linked pull request outside the round (`mergesInRound`, a draft) leaves the task's own pull
request as it was. -/
def DraftReviewApprovesNothing (rev : Stepping → Nat → Review → Stepping) : Prop :=
  ∀ st ti rv, (st.s.pullRequest.state != "" && rv.repo == st.s.pullRequest.repo &&
      rv.number == st.s.pullRequest.number) = false →
    (linkedIndex st.s.linked rv.repo rv.number).2 = true →
    mergesInRound (st.s.linked.getD (linkedIndex st.s.linked rv.repo rv.number).1 default) false = false →
    (rev st ti rv).s.pullRequest = st.s.pullRequest

/-- Over a round's wait on GitHub: a linked pull request outside the round (a draft) asks no wait, so two states whose
linked pull requests differ only where both hold a draft wait alike. -/
def DraftsWaitNothing (waits : State → Task → Bool) : Prop :=
  ∀ (s : State) (T : Task) (L' : List PullRequest), DraftsOnly s.linked L' → waits { s with linked := L' } T = waits s T

/-! ## The loop of `decideEach` over the linked pull requests -/

/-- A loop over `L`, counting from 0, that at each pass writes the linked pull request at its count where `c` holds of
the element and the count, keeps the rows. -/
theorem loop_rows {L : List PullRequest} {init : Stepping}
    {F : PullRequest → Stepping × Nat → Id (ForInStep (Stepping × Nat))}
    (c : PullRequest → Nat → Bool) (g : PullRequest → PullRequest)
    (hF : ∀ other r, F other r = if c other r.2 = true then
        ForInStep.yield ({ r.1 with s.linked := r.1.s.linked.set r.2 (g other) }, r.2 + 1)
      else ForInStep.yield (r.1, r.2 + 1)) :
    (Id.run (forIn L (init, 0) F)).1.s.rows = init.s.rows := by
  refine forIn_inv (fun b : Stepping × Nat => b.1.s.rows = init.s.rows) rfl fun a _ b hb => ?_
  rw [hF]
  split
  · exact hb
  · exact hb

/-- The same loop keeps the linked pull request at an index `j` where `c` does not hold of the element there. -/
theorem loop_keeps_index {L : List PullRequest} {init : Stepping}
    {F : PullRequest → Stepping × Nat → Id (ForInStep (Stepping × Nat))}
    (c : PullRequest → Nat → Bool) (g : PullRequest → PullRequest)
    (hF : ∀ other r, F other r = if c other r.2 = true then
        ForInStep.yield ({ r.1 with s.linked := r.1.s.linked.set r.2 (g other) }, r.2 + 1)
      else ForInStep.yield (r.1, r.2 + 1))
    (j : Nat) (hj : c (L.getD j default) j = false) :
    (Id.run (forIn L (init, 0) F)).1.s.linked.getD j default = init.s.linked.getD j default := by
  have hs : ∀ n, n < L.length → ∀ b : Stepping × Nat,
      (b.2 = n ∧ b.1.s.linked.getD j default = init.s.linked.getD j default) →
      (∃ b', F (L.getD n default) b = pure (ForInStep.yield b') ∧
        (b'.2 = n + 1 ∧ b'.1.s.linked.getD j default = init.s.linked.getD j default)) ∨
      (∃ b', F (L.getD n default) b = pure (ForInStep.done b') ∧ False) := by
    intro n _ b ⟨hn, hk⟩
    refine Or.inl ?_
    by_cases hc : c (L.getD n default) b.2 = true
    · refine ⟨({ b.1 with s.linked := b.1.s.linked.set b.2 (g (L.getD n default)) }, b.2 + 1), ?_, ?_, ?_⟩
      · rw [hF, ite_eq_left hc]
        rfl
      · show b.2 + 1 = n + 1
        rw [hn]
      · have hne : b.2 ≠ j := by
          intro he
          rw [hn] at he hc
          subst he
          rw [hj] at hc
          exact absurd hc (by decide)
        show (b.1.s.linked.set b.2 (g (L.getD n default))).getD j default = _
        rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hne, ← List.getD_eq_getElem?_getD]
        exact hk
    · refine ⟨(b.1, b.2 + 1), ?_, ?_, hk⟩
      · rw [hF, ite_eq_right hc]
        rfl
      · show b.2 + 1 = n + 1
        rw [hn]
  rcases forIn_pos_early L (init, 0) F
      (fun n (b : Stepping × Nat) => b.2 = n ∧ b.1.s.linked.getD j default = init.s.linked.getD j default)
      (fun _ => False) ⟨rfl, rfl⟩ hs with h | h
  · exact h.elim
  · exact h.2

/-! ## The copy keeps each rule -/

/-- The decision `d` written on `other`, its told marks kept: `decideEach`'s write of a linked pull request. -/
def decided (d : ReviewDecision) (other : PullRequest) : PullRequest :=
  { other with decision := { d with toldHead := other.decision.toldHead, toldState := other.decision.toldState,
                                    told := other.decision.told, stuck := other.decision.stuck } }

/-- The test of `decideEach`'s loop at the linked pull request `other` and the count `n`. -/
def sharesAt (d : ReviewDecision) (own linked : Bool) (li : Nat) (reviewed other : PullRequest) (n : Nat) : Bool :=
  linked && n == li || (own || linked && mergesInRound reviewed false) && mergesInRound other false &&
    d.head != "" && other.state == PullRequestOpen && other.head == d.head

/-- A review of a linked draft decides that draft alone (W2). -/
theorem decideEach_outsider : OutsiderDecidesItself decideEach := by
  intro st t rv d li entry hd
  unfold decideEach
  dsimp only [Id.run, pure, bind]
  split
  · rename_i hc
    simp only [hd, Bool.false_or, Bool.false_and, Bool.and_false, Bool.false_eq_true] at hc
  · refine ⟨loop_rows (sharesAt d false true li (st.s.linked.getD li default)) (decided d) (fun _ _ => rfl),
      fun i hi => ?_⟩
    refine loop_keeps_index (sharesAt d false true li (st.s.linked.getD li default)) (decided d) (fun _ _ => rfl) i ?_
    have hii : (i == li) = false := by simpa using hi
    simp only [sharesAt, hii, hd, Bool.false_or, Bool.false_and, Bool.and_false]

/-- No review decides a linked draft but the draft's own review (W2: "each other member of the round"). -/
theorem decideEach_no_outsider : NoOutsiderDecided decideEach := by
  intro st t rv d own li linked entry i hi hd
  have hc : sharesAt d own linked li (st.s.linked.getD li default) (st.s.linked.getD i default) i = false := by
    unfold sharesAt
    cases linked
    · simp only [hd, Bool.false_and, Bool.false_or, Bool.and_false]
    · have hii : (i == li) = false := by simpa using hi rfl
      simp only [hii, hd, Bool.true_and, Bool.false_or, Bool.false_and, Bool.and_false]
  unfold decideEach
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals
    exact loop_keeps_index (sharesAt d own linked li (st.s.linked.getD li default)) (decided d) (fun _ _ => rfl) i hc

theorem pr_ite {st x y : Stepping} {c : Prop} [Decidable c] (hx : c → x.s.pullRequest = st.s.pullRequest)
    (hy : ¬ c → y.s.pullRequest = st.s.pullRequest) : (if c then x else y).s.pullRequest = st.s.pullRequest := by
  by_cases h : c
  · simp only [h, ↓reduceIte]
    exact hx h
  · simp only [h, ↓reduceIte]
    exact hy h

/-- A review of a linked draft leaves the task's own pull request as it was: its approval starts at a review that
decides the round (R13 v117, W2). The proof splits `reviewOn` as `ApprovalBool.reviewOn_frame` does, for a review
that is not of the task's own pull request. -/
theorem reviewOn_draft_approves_nothing : DraftReviewApprovesNothing reviewOn := by
  intro st ti rv hown hl hd
  unfold reviewOn
  simp only [hown, hl, hd, Id.run, id_pure, id_bind, Bool.not_false, Bool.not_true,
    Bool.false_and, Bool.and_false, Bool.or_false, Bool.false_eq_true, ↓reduceIte]
  repeat' (with_reducible apply pr_ite <;> intro _)
  all_goals first
    | rfl
    | exact ApprovalBool.dismissal_loop_pr st rv _ rfl
    | exact ApprovalBool.decideEach_pr _ _ _ _ _ _ _ _

/-- Where `p` answers no for a draft, two lists that differ only where both hold a draft answer `any p` alike. -/
theorem any_draftsOnly {p : PullRequest → Bool} (hp : ∀ pr, pr.draft = true → p pr = false) :
    ∀ (L L' : List PullRequest), DraftsOnly L L' → L'.any p = L.any p
  | [], [], _ => rfl
  | [], _ :: _, h => False.elim h
  | _ :: _, [], h => False.elim h
  | a :: L, b :: L', h => by
    obtain ⟨hab, hrest⟩ : (a = b ∨ a.draft = true ∧ b.draft = true) ∧ DraftsOnly L L' := h
    rcases hab with rfl | ⟨ha, hb⟩
    · simp only [List.any_cons, any_draftsOnly hp L L' hrest]
    · simp only [List.any_cons, hp a ha, hp b hb, Bool.false_or, any_draftsOnly hp L L' hrest]

/-- The round's wait on GitHub reads only the members of the round (`mergesInRound`). -/
theorem roundWaits_drafts : DraftsWaitNothing roundWaits := by
  intro s T L' h
  unfold roundWaits
  dsimp only
  rw [any_draftsOnly (p := fun pr =>
      pr.state == PullRequestOpen && mergesInRound pr false && roundWaitsOnMergeState pr.decision pr false)
    (fun pr hd => by simp [mergesInRound, hd]) s.linked L' h]

/-- info: 'Workflow.RoundMembers.decideEach_outsider' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms decideEach_outsider
/-- info: 'Workflow.RoundMembers.decideEach_no_outsider' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms decideEach_no_outsider
/--
info: 'Workflow.RoundMembers.reviewOn_draft_approves_nothing' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms reviewOn_draft_approves_nothing
/-- info: 'Workflow.RoundMembers.roundWaits_drafts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms roundWaits_drafts

end Workflow.RoundMembers
