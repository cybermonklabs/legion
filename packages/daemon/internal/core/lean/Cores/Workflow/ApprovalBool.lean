import Cores.Workflow.ApprovalKept
import Cores.Workflow.PullRequestRules

/-!
# The approval is yes or no: what one step of the copy does to it

The approval records both a yes/no decision and the commit that was approved. Live workflow events
can turn no into yes in two ways: a taken approving review completion at the held head, or a
forward merge that recovers an approving completion recorded at its prior head.

`tellMerger_requires_approval` rules out a fresh merge mark without approval for the task
the writer reads, when that task has a reviewer. `step_reset_reads_no` covers changes
classified by `resetBy`: new work at a different head,
except a return to the exact commit already approved. `step_yes_only_by_approving_review`
identifies both sources of a new yes and the head bound to it. `step_merge_of_main_keeps`
keeps the whole approval unless that recovery applies; `step_base_change_keeps` keeps it
unconditionally when the head stays the same. GitHub review events leave state and effects unchanged.

The proofs use the exact approval frame `Ak` from `ApprovalKept`. The old `reviewOn` helper
is not on the live event path; its local frame still describes the helper itself.
The review-completion path is framed separately from the snapshot's commit change.

`Faults/ApprovalBool.lean` plants five faults, each refuted with a control; `Witnesses/ApprovalBool.lean` holds the
table of `resetBy`.
-/

namespace Workflow.ApprovalBool

open Workflow

set_option linter.unusedSimpArgs false

/-! ## The definitions' facts -/

theorem approval_ext {a b : Approval} (hy : a.yes = b.yes) (hh : a.head = b.head) : a = b := by
  cases a; cases b; cases hy; cases hh; rfl

theorem resetBy_change (o n : PullRequest) (w : Bool) :
    resetBy (.change o n w) =
      if (w && n.head != o.head &&
          !(o.approval.yes && o.approval.head != "" && n.head == o.approval.head)) = true then
        some ("the head changed without a forward merge of main", true)
      else none := rfl

/-- New work at a different head resets unless it returns to the exact nonempty approved head. -/
theorem resetBy_change_isSome (o n : PullRequest) (w : Bool) :
    (resetBy (.change o n w)).isSome = (w && n.head != o.head &&
      !(o.approval.yes && o.approval.head != "" && n.head == o.approval.head)) := by
  rw [resetBy_change]
  split <;> simp_all

theorem resetBy_change_at_approved_head (o n : PullRequest) (w : Bool)
    (hy : o.approval.yes = true) (hb : o.approval.head ≠ "") (hh : n.head = o.approval.head) :
    resetBy (.change o n w) = none := by
  have hb' : (o.approval.head != "") = true := bne_iff_ne.mpr hb
  simp [resetBy_change, hy, hb', hh]

private theorem resetBy_change_head (old new new' : PullRequest) (w : Bool) (h : new'.head = new.head) :
    resetBy (.change old new' w) = resetBy (.change old new w) := by
  simp only [resetBy_change, h]

theorem resetBy_review_isSome (rv : Review) :
    (resetBy (.review rv)).isSome = (rv.state == "dismissed" || rv.state == DecisionChangesRequested) := by
  unfold resetBy
  by_cases h1 : rv.state = "dismissed"
  · simp [h1]
  · by_cases h2 : rv.state = DecisionChangesRequested
    · simp [h1, h2, DecisionChangesRequested]
    · have h2' : ¬ rv.state = "changes_requested" := h2
      simp [h1, h2', DecisionChangesRequested]

/-- The gate keeps the entire approval unless a change resets a yes to the default approval. -/
def changed (old : PullRequest) (p : PullRequestEvent) : Approval :=
  if (resetBy (.change old p.pullRequest p.newWork)).isSome && old.approval.yes then default else old.approval

theorem gatePull_approval (old : PullRequest) (p : PullRequestEvent) :
    (gatePull old p).approval = changed old p := by
  unfold gatePull changed
  dsimp only
  rw [resetBy_change_head old p.pullRequest _ p.newWork rfl]
  cases hr : resetBy (.change old p.pullRequest p.newWork) with
  | none => rfl
  | some reason =>
    rcases reason with ⟨why, testing⟩
    cases hy : old.approval.yes <;> simp [hy]

theorem gatePull_mergerTold (old : PullRequest) (p : PullRequestEvent) :
    (gatePull old p).mergerTold = old.mergerTold := by
  unfold gatePull
  dsimp only
  split
  · split <;> rfl
  · rfl

theorem changed_yes {old : PullRequest} {p : PullRequestEvent} (h : (changed old p).yes = true) :
    old.approval.yes = true := by
  unfold changed at h
  split at h
  · cases h
  · exact h

/-- No new work, or no new head: the approval as it was. -/
theorem changed_keeps {old : PullRequest} {p : PullRequestEvent}
    (h : p.newWork = false ∨ p.pullRequest.head = old.head) : changed old p = old.approval := by
  unfold changed
  rcases h with h | h <;> simp [resetBy_change, h]

/-- A reset event leaves no. -/
theorem changed_no {old : PullRequest} {p : PullRequestEvent}
    (h : (resetBy (.change old p.pullRequest p.newWork)).isSome = true) : (changed old p).yes = false := by
  cases hy : old.approval.yes <;> simp [changed, h, hy] <;> rfl

/-! ## The writers, in the frame -/

/-- A stepping whose approval is `a` and whose mark is `m0` keeps the frame `⟨a, m0⟩`. -/
theorem ak_exact {st : Stepping} {a : Approval} {m0 : String} (ha : st.s.pullRequest.approval = a)
    (hm : st.s.pullRequest.mergerTold = m0) : Ak ⟨a, m0⟩ st :=
  ⟨ha, fun _ => Or.inl hm⟩

/-- `resetApproval` leaves no where the approval read yes, else the approval as it was; a stepping whose mark is `m0`
or a hold keeps the frame of what it leaves, whether or not the task stands at its merge (Go 095e77b9). -/
theorem resetApproval_frame (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool)
    {m0 : String} (hm : MergerMark m0 st.s.pullRequest.mergerTold) :
    Ak ⟨if st.s.pullRequest.approval.yes = true then default else st.s.pullRequest.approval, m0⟩
      (resetApproval st ti why stale newCommit) := by
  unfold resetApproval
  by_cases hy : st.s.pullRequest.approval.yes = true
  · simp only [hy, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    have h0 : Ak ⟨(default : Approval), m0⟩
        { st with s.pullRequest.approval := default, s.pullRequest.resetWhy := why } := ⟨rfl, fun _ => hm⟩
    split
    · exact Ak.rerunAgain h0
    · exact h0
  · have hn : st.s.pullRequest.approval.yes = false := by simpa using hy
    simp only [hn, Bool.not_false, ↓reduceIte, Bool.false_eq_true]
    exact ⟨rfl, fun _ => hm⟩

theorem resetApproval_no_frame (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool)
    {m0 : String} (hm : MergerMark m0 st.s.pullRequest.mergerTold) :
    ∃ A', Ak ⟨A', m0⟩ (resetApproval st ti why stale newCommit) ∧ A'.yes = false := by
  refine ⟨_, resetApproval_frame st ti why stale newCommit hm, ?_⟩
  by_cases hy : st.s.pullRequest.approval.yes = true
  · simp [hy]
  · simp [hy]

/-- `resetOn` of a reset event leaves no: it resets an approval that reads yes, and where it reads no a new commit at
the merge runs the stale steps again (`rerunAgain`), keeping it; of another event, the stepping as it was. -/
theorem resetOn_frame (st : Stepping) (ti : Nat) (x : OwnEvent) {m0 : String}
    (hm : MergerMark m0 st.s.pullRequest.mergerTold) :
    ∃ A', Ak ⟨A', m0⟩ (resetOn st ti x) ∧
      ((resetBy x).isSome = true → A'.yes = false) ∧ ((resetBy x).isSome = false → A' = st.s.pullRequest.approval) := by
  unfold resetOn
  split
  · rename_i why testing hx
    dsimp only
    split
    · obtain ⟨A', hA, hno⟩ := resetApproval_no_frame st ti why
        (stalePlaces st.s (st.s.tasks.getD ti default) testing) testing hm
      exact ⟨A', hA, fun _ => hno, fun h => (by rw [hx] at h; cases h)⟩
    · rename_i hy
      have hn : st.s.pullRequest.approval.yes = false := by simpa using hy
      split
      · exact ⟨_, Ak.rerunAgain ⟨rfl, fun _ => hm⟩, fun _ => hn, fun h => by simp [hx] at h⟩
      · exact ⟨_, ⟨rfl, fun _ => hm⟩, fun _ => hn, fun h => by simp [hx] at h⟩
  · rename_i hx
    exact ⟨_, ⟨rfl, fun _ => hm⟩, fun h => (by rw [hx] at h; cases h), fun _ => rfl⟩

/-- `startApproval` sets yes only where its decision approves the head; it sets no or keeps the approval otherwise. -/
theorem startApproval_frame (st : Stepping) (d : ReviewDecision) (rv : Review) {m0 : String}
    (hm : MergerMark m0 st.s.pullRequest.mergerTold) :
    ∃ A', Ak ⟨A', m0⟩ (startApproval st d rv) ∧
      (A'.yes = true → st.s.pullRequest.approval.yes = true ∨
        d.state = DecisionApproved ∧ d.head ≠ "" ∧ d.head = st.s.pullRequest.head) ∧
      (d.state ≠ DecisionApproved → (resetBy (.review rv)).isSome = true → A'.yes = false) := by
  unfold startApproval
  dsimp only
  by_cases hd : d.state = DecisionApproved
  · simp only [hd, beq_self_eq_true, ↓reduceIte]
    by_cases hh : (d.head == "" || d.head != st.s.pullRequest.head) = true
    · simp only [hh, ↓reduceIte]
      exact ⟨_, ⟨rfl, fun _ => hm⟩, fun h => Or.inl h, fun h => by simp_all⟩
    · simp only [hh, Bool.false_eq_true, ↓reduceIte]
      simp only [Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hh
      exact ⟨{ yes := true }, ⟨rfl, fun h => (by cases h)⟩, fun _ => Or.inr ⟨by simp [hd], hh.1, hh.2⟩,
        fun h => by simp_all⟩
  · have hd' : (d.state == DecisionApproved) = false := by simpa using hd
    simp only [hd', Bool.false_eq_true, ↓reduceIte]
    by_cases hr : (st.s.pullRequest.approval.yes && (resetBy (.review rv)).isSome) = true
    · simp only [hr, ↓reduceIte]
      exact ⟨{ yes := false }, ⟨rfl, fun _ => hm⟩, fun h => (by cases h), fun _ _ => rfl⟩
    · simp only [hr, Bool.false_eq_true, ↓reduceIte]
      refine ⟨_, ⟨rfl, fun _ => hm⟩, fun h => Or.inl h, fun _ hs => ?_⟩
      simp only [Bool.and_eq_true, hs, and_true] at hr
      simpa using hr

/-! ## The pull request through the review's own writes

`reviewOn` writes the pull request only through its consumption of the review (`seenBy`, which writes the reviews
consumed) and its writers; the dismissal's loop and `decideEach` write the rows and the linked pull requests. -/

theorem seenBy_approval (pr : PullRequest) (rv : Review) : (seenBy pr rv).approval = pr.approval := by
  unfold seenBy
  split <;> rfl

theorem seenBy_mergerTold (pr : PullRequest) (rv : Review) : (seenBy pr rv).mergerTold = pr.mergerTold := by
  unfold seenBy
  split <;> rfl

theorem seenBy_head (pr : PullRequest) (rv : Review) : (seenBy pr rv).head = pr.head := by
  unfold seenBy
  split <;> rfl

theorem seenBy_state (pr : PullRequest) (rv : Review) : (seenBy pr rv).state = pr.state := by
  unfold seenBy
  split <;> rfl

/-- A loop of a review's writes over the linked pull requests that keeps the pull request at every pass keeps it. -/
theorem forIn_keeps_pr {α : Type} (l : List α) (init : Stepping × Nat)
    (f : α → Stepping × Nat → Id (ForInStep (Stepping × Nat))) (P : PullRequest) (h0 : init.1.s.pullRequest = P)
    (hf : ∀ a b, b.1.s.pullRequest = P → (Id.run (f a b)).value.1.s.pullRequest = P) :
    (forIn l init f).1.s.pullRequest = P :=
  forIn_inv (fun b : Stepping × Nat => b.1.s.pullRequest = P) h0 (fun a _ b hb => hf a b hb)

theorem decideEach_pr (st : Stepping) (t : Task) (rv : Review) (d : ReviewDecision) (own : Bool) (li : Nat)
    (linked : Bool) (entry : Run) : (decideEach st t rv d own li linked entry).s.pullRequest = st.s.pullRequest := by
  unfold decideEach
  simp only [Id.run, id_pure, id_bind, id_run]
  split
  · split <;>
    · apply forIn_keeps_pr _ _ _ _ rfl
      intro a b hb
      dsimp only
      split <;> exact hb
  · apply forIn_keeps_pr _ _ _ _ rfl
    intro a b hb
    dsimp only
    split <;> exact hb

/-- What a review event may leave of the approval of `st`, a stepping whose mark is `m0`: an approval `A'` of the frame
of `m0`, which reads yes only where `st`'s did, or the review approves the head of the task's pull request. -/
def RvOk (st : Stepping) (rv : Review) (m0 : String) (x : Stepping) : Prop :=
  ∃ A', Ak ⟨A', m0⟩ x ∧ (A'.yes = true → st.s.pullRequest.approval.yes = true ∨
    rv.state = DecisionApproved ∧ rv.head ≠ "" ∧ rv.head = st.s.pullRequest.head)

theorem rvOk_ite {st : Stepping} {rv : Review} {m0 : String} {c : Prop} [Decidable c] {a b : Stepping}
    (ha : c → RvOk st rv m0 a) (hb : ¬ c → RvOk st rv m0 b) : RvOk st rv m0 (if c then a else b) := by
  by_cases h : c
  · simp only [h, ↓reduceIte]
    exact ha h
  · simp only [h, ↓reduceIte]
    exact hb h

theorem rvOk_mono {st : Stepping} {rv : Review} {m0 : String} {x y : Stepping} (h : RvOk st rv m0 x)
    (hk : ∀ A, Ak A x → Ak A y) : RvOk st rv m0 y := by
  obtain ⟨A', hA, himp⟩ := h
  exact ⟨A', hk _ hA, himp⟩

theorem rvOk_keep {st : Stepping} {rv : Review} {m0 : String} {x : Stepping}
    (ha : x.s.pullRequest.approval = st.s.pullRequest.approval) (hm : x.s.pullRequest.mergerTold = m0) :
    RvOk st rv m0 x :=
  ⟨_, ak_exact ha hm, fun h => Or.inl (ha ▸ h)⟩

theorem rvOk_resetOn {st : Stepping} {rv : Review} {m0 : String} (X : Stepping) (ti : Nat) (x : OwnEvent)
    (ha : X.s.pullRequest.approval = st.s.pullRequest.approval) (hm : X.s.pullRequest.mergerTold = m0) :
    RvOk st rv m0 (resetOn X ti x) := by
  obtain ⟨A', hA, hs, hn⟩ := resetOn_frame X ti x (m0 := m0) (Or.inl hm)
  refine ⟨A', hA, fun h => ?_⟩
  cases hx : (resetBy x).isSome
  · rw [hn hx, ha] at h
    exact Or.inl h
  · rw [hs hx] at h
    cases h

theorem rvOk_startApproval {st : Stepping} {rv : Review} {m0 : String} (X : Stepping) (d : ReviewDecision)
    (ha : X.s.pullRequest.approval = st.s.pullRequest.approval) (hm : X.s.pullRequest.mergerTold = m0)
    (hh : X.s.pullRequest.head = st.s.pullRequest.head)
    (hd : d.state = DecisionApproved → rv.state = DecisionApproved ∧ d.head = rv.head) :
    RvOk st rv m0 (startApproval X d rv) := by
  obtain ⟨A', hA, himp, -⟩ := startApproval_frame X d rv (m0 := m0) (Or.inl hm)
  refine ⟨A', hA, fun h => ?_⟩
  rcases himp h with h1 | ⟨h1, h2, h3⟩
  · rw [ha] at h1
    exact Or.inl h1
  · obtain ⟨hs, hhd⟩ := hd h1
    rw [← hhd]
    exact Or.inr ⟨hs, h2, h3.trans hh⟩

/-- The dismissal's loop over the linked pull requests keeps the task's own pull request. -/
theorem dismissal_loop_pr (st : Stepping) (rv : Review) (init : Stepping × Nat)
    (h0 : init.1.s.pullRequest = st.s.pullRequest) :
    (forIn (m := Id) st.s.linked init fun other (r : Stepping × Nat) =>
      if (other.decision.review == rv.id) = true then
        ForInStep.yield ({ r.1 with s.linked := r.1.s.linked.set r.2 { other with decision := takenBack other.decision } },
          r.2 + 1)
      else ForInStep.yield (r.1, r.2 + 1)).1.s.pullRequest = st.s.pullRequest :=
  forIn_keeps_pr _ _ _ _ h0 (fun _ b hb => by dsimp only; split <;> exact hb)

/-- What the review event leaves of the approval: the approval it read, or a write of `resetOn` or `startApproval`. It
reads yes only where it read yes, or the review approves the head of the task's pull request. The proof splits on
whether the review is of the task's own pull request, so the review's consumption is one write, and closes each exit of
`reviewOn` with the one lemma of its writer. -/
theorem reviewOn_frame (st : Stepping) (ti : Nat) (rv : Review) {m0 : String}
    (hm : st.s.pullRequest.mergerTold = m0) : RvOk st rv m0 (reviewOn st ti rv) := by
  have hsb := seenBy_approval st.s.pullRequest rv
  have hsm : (seenBy st.s.pullRequest rv).mergerTold = m0 := (seenBy_mergerTold _ _).trans hm
  have hsh := seenBy_head st.s.pullRequest rv
  unfold reviewOn
  by_cases ho : (st.s.pullRequest.state != "" && rv.repo == st.s.pullRequest.repo &&
      rv.number == st.s.pullRequest.number) = true
  · simp only [ho, Id.run, id_pure, id_bind, id_run, Bool.not_true, Bool.false_and, Bool.false_eq_true,
      ↓reduceIte]
    repeat' (with_reducible apply rvOk_ite <;> intro _)
    all_goals first
      | with_reducible exact rvOk_keep rfl hm
      | with_reducible exact rvOk_keep hsb hsm
      | with_reducible exact (rvOk_resetOn _ ti _ (congrArg PullRequest.approval
          (dismissal_loop_pr st rv _ rfl)) ((congrArg PullRequest.mergerTold (dismissal_loop_pr st rv _ rfl)).trans hm))
      | with_reducible exact rvOk_resetOn _ ti _ hsb hsm
      | with_reducible exact (rvOk_mono (rvOk_startApproval _ _ hsb hsm hsh
          (fun h => absurd h (by with_unfolding_all decide))) (fun A h => Ak.tellRejection h))
      | with_reducible exact (rvOk_mono (rvOk_startApproval _ _ hsb hsm hsh
          (fun h => absurd h (by with_unfolding_all decide))) (fun A h => Ak.returnWork (Ak.clearReruns h)))
      | with_reducible exact (rvOk_startApproval _ _
          ((congrArg PullRequest.approval (decideEach_pr _ _ _ _ _ _ _ _)).trans hsb)
          ((congrArg PullRequest.mergerTold (decideEach_pr _ _ _ _ _ _ _ _)).trans hsm)
          ((congrArg PullRequest.head (decideEach_pr _ _ _ _ _ _ _ _)).trans hsh)
          (fun h => by with_unfolding_all exact ⟨h, rfl⟩))
      | with_reducible exact (rvOk_keep ((congrArg PullRequest.approval (decideEach_pr _ _ _ _ _ _ _ _)).trans hsb)
          ((congrArg PullRequest.mergerTold (decideEach_pr _ _ _ _ _ _ _ _)).trans hsm))
  · have hf : (st.s.pullRequest.state != "" && rv.repo == st.s.pullRequest.repo &&
        rv.number == st.s.pullRequest.number) = false := by simpa using ho
    simp only [hf, Id.run, id_pure, id_bind, id_run, Bool.not_false, Bool.true_and, Bool.false_and,
      Bool.false_eq_true, ↓reduceIte]
    repeat' (with_reducible apply rvOk_ite <;> intro _)
    all_goals first
      | with_reducible exact rvOk_keep rfl hm
      | with_reducible exact (rvOk_keep (congrArg PullRequest.approval (dismissal_loop_pr st rv _ rfl))
          ((congrArg PullRequest.mergerTold (dismissal_loop_pr st rv _ rfl)).trans hm))
      | with_reducible exact (rvOk_startApproval _ _ (congrArg PullRequest.approval (decideEach_pr _ _ _ _ _ _ _ _))
          ((congrArg PullRequest.mergerTold (decideEach_pr _ _ _ _ _ _ _ _)).trans hm)
          (congrArg PullRequest.head (decideEach_pr _ _ _ _ _ _ _ _))
          (fun h => by with_unfolding_all exact ⟨h, rfl⟩))
      | with_reducible exact (rvOk_keep (congrArg PullRequest.approval (decideEach_pr _ _ _ _ _ _ _ _))
          ((congrArg PullRequest.mergerTold (decideEach_pr _ _ _ _ _ _ _ _)).trans hm))

/-! ## The review event's resets -/

/-- R27, "Who decides" and "A review of an earlier run" (INFRA-3570 spec v109), of the review `rv` for the task at
`ti` in `s`: it is not consumed while the review step waits for its agent, it is no review of an earlier run of the
review step (a person's review with no submission time is of this run), it is newer than the reviews the task's pull
request consumed, and it is the review App's for the reviewer's claim at the pull request's head, or a person's with
write access; and under `review_on_github: comment` it is no review of the review App (Go 3b21d9cd, `reviewOn`).
Restated for Go 3b21d9cd (old form: without the last conjunct). -/
def Decides (s : State) (ti : Nat) (rv : Review) : Prop :=
  let t := s.tasks.getD ti default
  let run := entryRun s.runs t.id (rolePlace t Reviewer) Reviewer
  ¬ (rv.byApp = true ∧ t.wait = WaitAgent) ∧
  ¬ (rv.byApp = true ∧ rv.entry ≠ 0 ∧ run.2 = true ∧ rv.entry ≠ run.1.entry) ∧
  ¬ (rv.byApp = false ∧ rv.submitted ≠ 0 ∧ run.1.raisedAt ≠ 0 ∧ rv.submitted + answerSkew < run.1.raisedAt) ∧
  reviewFresh s.pullRequest rv = true ∧
  (rv.byApp = true → reviewerClaim s t ≠ "" ∧ rv.claim = reviewerClaim s t ∧ rv.head = s.pullRequest.head) ∧
  (rv.byApp = false → rv.canWrite = true) ∧
  ¬ (rv.byApp = true ∧ s.pullRequest.commentReviews = true)

/-- A review of the task's own pull request: it is held, and the review names its repository and number. -/
def OwnReview (s : State) (rv : Review) : Prop :=
  s.pullRequest.state ≠ "" ∧ rv.repo = s.pullRequest.repo ∧ rv.number = s.pullRequest.number

/-- An expiry can send a notice but does not consume a pull request snapshot. -/
def snapshotSkips (s : State) (p : PullRequestEvent) : Bool :=
  (p.cause == CauseDeferredReviewExpired) || roundSkips s p

/-- The task's own pull request moved to a new-work head that this event processes. -/
def ResetEvent (s : State) (e : Event) : Prop :=
  e.kind = EventPullRequest ∧ (taskIndex s.tasks e.pullRequest.task).2 = true ∧
  e.pullRequest.cause ≠ CauseReview ∧ State.ownsPullRequest s e.pullRequest.pullRequest = true ∧
    (resetBy (.change s.pullRequest e.pullRequest.pullRequest e.pullRequest.newWork)).isSome = true ∧
    snapshotSkips s e.pullRequest = false

/-- The approval of `x` reads no. -/
def NoOk (x : Stepping) : Prop := x.s.pullRequest.approval.yes = false

theorem noOk_ite {c : Prop} [Decidable c] {a b : Stepping} (ha : c → NoOk a) (hb : ¬ c → NoOk b) :
    NoOk (if c then a else b) := by
  by_cases h : c
  · simp only [h, ↓reduceIte]
    exact ha h
  · simp only [h, ↓reduceIte]
    exact hb h

/-- A function the frame walks keeps the approval. -/
theorem approval_kept {x y : Stepping} (hk : ∀ A, Ak A x → Ak A y) : y.s.pullRequest.approval = x.s.pullRequest.approval :=
  (hk ⟨x.s.pullRequest.approval, x.s.pullRequest.mergerTold⟩ (ak_exact rfl rfl)).1

/-- A reset review event of the task's own pull request leaves the approval reading no: a dismissal, or a request for
changes that decides (R27). -/
theorem reviewOn_reset (s : State) (t : Core.Time) (ti : Nat) (rv : Review) (ho : OwnReview s rv)
    (hr : rv.state = "dismissed" ∧ rv.id ≠ 0 ∨ rv.state = DecisionChangesRequested ∧ Decides s ti rv) :
    (reviewOn { s, effects := [], «at» := t } ti rv).s.pullRequest.approval.yes = false := by
  obtain ⟨hs0, hrepo, hnum⟩ := ho
  have hown : (s.pullRequest.state != "" && rv.repo == s.pullRequest.repo &&
      rv.number == s.pullRequest.number) = true := by
    simp [hs0, hrepo, hnum]
  have hsome : (resetBy (.review rv)).isSome = true := by
    rw [resetBy_review_isSome]
    rcases hr with ⟨h, -⟩ | ⟨h, -⟩ <;> simp [h, DecisionChangesRequested]
  have hno : ∀ X : Stepping, NoOk (resetOn X ti (.review rv)) := fun X => by
    obtain ⟨A', hA, hs, -⟩ := resetOn_frame X ti (.review rv) (m0 := X.s.pullRequest.mergerTold) (Or.inl rfl)
    unfold NoOk
    rw [hA.1]
    exact hs hsome
  have hstart : ∀ (X : Stepping) (d : ReviewDecision), d.state ≠ DecisionApproved →
      NoOk (startApproval X d rv) := fun X d hd => by
    obtain ⟨A', hA, -, h3⟩ := startApproval_frame X d rv (m0 := X.s.pullRequest.mergerTold) (Or.inl rfl)
    unfold NoOk
    rw [hA.1]
    exact h3 hd hsome
  have hdef : (default : ReviewDecision).state ≠ DecisionApproved := by with_unfolding_all decide
  show NoOk _
  unfold reviewOn
  simp only [hown, Id.run, id_pure, id_bind, id_run, Bool.not_true, Bool.false_and, Bool.false_eq_true,
    ↓reduceIte, Bool.true_and, Bool.true_or]
  rcases hr with ⟨hd, hid⟩ | ⟨hc, hD1, hD2, hD3, hD4, hD5, hD6, hD7⟩
  · have hd' : (rv.state == "dismissed") = true := by simp [hd]
    have hid' : (rv.id == 0) = false := by simpa using hid
    simp only [hd', hid', ↓reduceIte, Bool.false_eq_true]
    apply noOk_ite <;> intro _ <;> exact hno _
  · have hd' : (rv.state == "dismissed") = false := by rw [hc]; decide
    have hc' : (rv.state != DecisionApproved && rv.state != DecisionChangesRequested) = false := by
      rw [hc]; decide
    have hc'' : (rv.state == DecisionChangesRequested) = true := by rw [hc]; decide
    simp only [hd', hc', hc'', Bool.false_eq_true, ↓reduceIte, Bool.true_and]
    repeat' (with_reducible apply noOk_ite <;> intro h)
    all_goals first
      | with_reducible exact hno _
      | with_reducible exact hstart _ _ (by rw [hc]; with_unfolding_all decide)
      | with_reducible exact hstart _ _ (by simp [hc, DecisionChangesRequested, DecisionApproved])
      | (unfold NoOk
         rw [approval_kept (fun A h => Ak.tellRejection h)]
         exact hstart _ _ hdef)
      | (unfold NoOk
         rw [approval_kept (fun A h => Ak.returnWork (Ak.clearReruns h))]
         exact hstart _ _ hdef)
      | (unfold NoOk
         simpa using h)
      | exact absurd (by simpa using h) hD1
      | exact absurd (by simpa using h) hD2
      -- Go 3b21d9cd: under `review_on_github: comment` a review of the review App decides nothing (`Decides`'s last
      -- conjunct).
      | exact absurd ⟨by assumption, by assumption⟩ hD7
      | (exfalso
         revert h
         simp only [Bool.and_eq_true, decide_eq_true_eq]
         intro ⟨⟨⟨h1, h2⟩, h3⟩, h4⟩
         exact hD3 ⟨by simpa using h1, by simpa using h2, by simpa using h3, h4⟩)
      | (unfold NoOk
         simp only [seenBy_approval]
         simp_all [and_assoc]
         done)
      | (exfalso
         simp_all [and_assoc, reviewerClaim]
         done)

/-! ## The step -/

/-- A reset changes a yes to the default approval; the already-no path may rerun but
keeps the entire old approval. If the change is not a reset, `resetOn` is the identity. -/
theorem resetOn_change_frame (X : Stepping) (ti : Nat) (old : PullRequest) (w : Bool) {m0 : String}
    (hm : MergerMark m0 X.s.pullRequest.mergerTold) (ha : X.s.pullRequest.approval = old.approval) :
    Ak ⟨if (resetBy (.change old X.s.pullRequest w)).isSome && old.approval.yes then default else old.approval,
      m0⟩ (resetOn X ti (.change old X.s.pullRequest w)) := by
  cases hr : resetBy (.change old X.s.pullRequest w) with
  | none =>
    simpa only [resetOn, hr, Option.isSome, Bool.false_and, Bool.false_eq_true, ↓reduceIte] using
      (show Ak ⟨old.approval, m0⟩ X from ⟨ha, fun _ => hm⟩)
  | some reason =>
    rcases reason with ⟨why, testing⟩
    simp only [resetOn, hr, Option.isSome, Bool.true_and]
    by_cases hy : old.approval.yes = true
    · have hx : X.s.pullRequest.approval.yes = true := by simpa only [ha] using hy
      simpa only [hx, hy, ↓reduceIte] using
        (resetApproval_frame X ti why (stalePlaces X.s (X.s.tasks.getD ti default) testing) testing hm)
    · have hx : ¬ X.s.pullRequest.approval.yes = true := by simpa only [ha] using hy
      simp only [hx, hy, ↓reduceIte]
      split
      · exact Ak.rerunAgain ⟨ha, fun _ => hm⟩
      · exact ⟨ha, fun _ => hm⟩

theorem resetOn_return_exact_noop (X : Stepping) (ti : Nat) (old : PullRequest) (w : Bool)
    (hy : old.approval.yes = true) (hb : old.approval.head ≠ "") (hh : X.s.pullRequest.head = old.approval.head) :
    resetOn X ti (.change old X.s.pullRequest w) = X := by
  simp only [resetOn, resetBy_change_at_approved_head old X.s.pullRequest w hy hb hh]

/-- A non-gate change can also recover approval on a forward head move. -/
def changedAt (s : State) (ti : Nat) (p : PullRequestEvent) : Approval :=
  if p.newWork then changed s.pullRequest p
  else if s.pullRequest.head != p.pullRequest.head then carriedApproval s ti p.pullRequest s.pullRequest.head
  else s.pullRequest.approval

theorem changeOn_frame (st : Stepping) (ti : Nat) (p : PullRequestEvent) {m0 : String}
    (hm : MergerMark m0 st.s.pullRequest.mergerTold) :
    Ak ⟨if State.ownsPullRequest st.s p.pullRequest = true then changedAt st.s ti p
      else st.s.pullRequest.approval, m0⟩ (changeOn st ti p) := by
  unfold changeOn
  simp only [Id.run, id_pure, id_bind, id_run]
  split
  · apply Ak.tellMerger
    unfold changedAt
    by_cases hw : p.newWork = true
    · simp only [hw, ↓reduceIte]
      have h := resetOn_change_frame
        { st with s.pullRequest := { p.pullRequest with
          approval := st.s.pullRequest.approval, resetWhy := st.s.pullRequest.resetWhy,
          mergerTold := st.s.pullRequest.mergerTold, seenAt := st.s.pullRequest.seenAt,
          seenId := st.s.pullRequest.seenId } } ti st.s.pullRequest true hm rfl
      rw [resetBy_change_head st.s.pullRequest p.pullRequest _ true rfl] at h
      simpa only [hw, changed] using h
    · simp only [hw, ↓reduceIte]
      by_cases hh : (st.s.pullRequest.head != p.pullRequest.head) = true
      · simp only [hh, ↓reduceIte]
        exact carryLegacyApproval_frame _ ti st.s.pullRequest.head hm
      · simp only [hh, ↓reduceIte]
        exact ⟨rfl, fun _ => hm⟩
  · split <;> exact ⟨rfl, fun _ => hm⟩

/-- The gate's own event as the frame reads it: `changed` on the task's own pull request, else nothing. -/
theorem pullRequestEvent_kept (s : State) (t : Core.Time) (p : PullRequestEvent) :
    KeptAs ⟨if State.ownsPullRequest s p.pullRequest = true then changed s.pullRequest p else s.pullRequest.approval,
      s.pullRequest.mergerTold⟩ (pullRequestEvent s t p) := by
  by_cases ho : State.ownsPullRequest s p.pullRequest = true
  · have h := pullRequestEvent_frame s t p ho
    rw [gatePull_approval] at h
    simpa only [ho, ↓reduceIte] using h
  · have hf : State.ownsPullRequest s p.pullRequest = false := by simpa using ho
    have he : pullRequestEvent s t p = (s, []) := by
      unfold pullRequestEvent
      simp only [hf, Bool.not_false, ↓reduceIte, id_pure, id_run]
    rw [he]
    simp only [hf, Bool.false_eq_true, ↓reduceIte]
    exact ⟨rfl, fun _ => Or.inl rfl⟩

/-- A widened fact uses the gate at implementing and the change path at other places. -/
def roundChanged (s : State) (ti : Nat) (p : PullRequestEvent) : Approval :=
  if standing (s.tasks.getD ti default) == Implementing then changed s.pullRequest p else changedAt s ti p

/-- The widened event of a change that reads the snapshot: the gate's own event at implementing,
else `changeOn` and round settlement. -/
theorem roundEvent_change_read (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : p.cause ≠ CauseReview)
    (hk : snapshotSkips s p = false) :
    KeptAs ⟨if State.ownsPullRequest s p.pullRequest = true ∧ (taskIndex s.tasks p.task).2 = true then
        roundChanged s (taskIndex s.tasks p.task).1 p else s.pullRequest.approval, s.pullRequest.mergerTold⟩
      (roundEvent s t p) := by
  have hcb : (p.cause == CauseReview) = false := by simpa using hc
  have hex : (p.cause == CauseDeferredReviewExpired) = false := by
    cases he : (p.cause == CauseDeferredReviewExpired) <;> simp_all [snapshotSkips]
  have hsk : roundSkips s p = false := by simpa [snapshotSkips, hex] using hk
  unfold roundSkips at hsk
  unfold roundEvent
  cases hx : taskIndex s.tasks p.task with
  | mk ti found =>
    simp only [hx] at hsk
    cases found
    · simp only [hcb, Bool.not_false, ↓reduceIte, Id.run, id_pure, id_run, Bool.false_eq_true, and_false]
      exact ⟨rfl, fun _ => Or.inl rfl⟩
    · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, Id.run, id_pure, id_bind, id_run, hcb, hsk, hex,
        bne_iff_ne, ne_eq, and_true, Bool.and_true]
      by_cases hs : (standing (s.tasks.getD ti default) == Implementing) = true
      · simp only [roundChanged, hs, ↓reduceIte]
        exact pullRequestEvent_kept s t p
      · simp only [roundChanged, hs, ↓reduceIte, Bool.false_eq_true]
        have h := changeOn_frame { s, effects := [], «at» := t } ti p (m0 := s.pullRequest.mergerTold) (Or.inl rfl)
        exact keptAs_of (ak_ite h (Ak.roundAfter h))

theorem roundEvent_expiry_frame (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hex : p.cause = CauseDeferredReviewExpired) : ApprovalKept s (roundEvent s t p) := by
  have hcb : (CauseDeferredReviewExpired == CauseReview) = false := by decide
  unfold roundEvent
  simp only [hex, hcb, beq_self_eq_true, Bool.false_eq_true, ↓reduceIte, Id.run, id_pure, id_bind, id_run]
  repeat' split
  all_goals first
    | exact approvalKept_same s
    | (apply approvalKept_of
       repeat' (first | exact ak_init s t | ak_step))

/-- A widened fact either keeps the approval or uses the path that consumes its snapshot. -/
theorem roundEvent_change (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : p.cause ≠ CauseReview) :
    KeptAs ⟨if State.ownsPullRequest s p.pullRequest = true ∧ (taskIndex s.tasks p.task).2 = true ∧
        snapshotSkips s p = false then roundChanged s (taskIndex s.tasks p.task).1 p
        else s.pullRequest.approval, s.pullRequest.mergerTold⟩
      (roundEvent s t p) := by
  cases hk : snapshotSkips s p
  · have h := roundEvent_change_read s t p hc hk
    by_cases ho : State.ownsPullRequest s p.pullRequest = true ∧ (taskIndex s.tasks p.task).2 = true
    · rw [ite_eq_left ho] at h
      rw [ite_eq_left ⟨ho.1, ho.2, rfl⟩]
      exact h
    · rw [ite_eq_right ho] at h
      rw [ite_eq_right fun h' => ho ⟨h'.1, h'.2.1⟩]
      exact h
  · rw [ite_eq_right fun h' => Bool.noConfusion h'.2.2]
    by_cases hex : p.cause = CauseDeferredReviewExpired
    · exact roundEvent_expiry_frame s t p hex
    · have hsk : roundSkips s p = true := by simpa [snapshotSkips, hex] using hk
      rw [roundEvent_skips hsk]
      exact approvalKept_same s

/-- The original gate cause uses the gate regardless of the task's place. -/
def observedChange (s : State) (p : PullRequestEvent) : Approval :=
  if p.cause = "" then changed s.pullRequest p else roundChanged s (taskIndex s.tasks p.task).1 p

/-- The gate and widened snapshot paths share the same exact approval frame. -/
theorem pullRequestStep_change (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : p.cause ≠ CauseReview) :
    KeptAs ⟨if State.ownsPullRequest s p.pullRequest = true ∧ (p.cause = "" ∨ (taskIndex s.tasks p.task).2 = true) ∧
        snapshotSkips s p = false then observedChange s p else s.pullRequest.approval, s.pullRequest.mergerTold⟩
      (pullRequestStep s t p) := by
  unfold pullRequestStep
  by_cases hc0 : p.cause = ""
  · have hd : (("" : String) == CauseDeferredReviewExpired) = false := by decide
    have hk : snapshotSkips s p = false := by
      simp only [snapshotSkips, roundSkips, hc0, hd, roundOnly_gate, Bool.false_or, Bool.false_and]
    have hc0b : (p.cause == "") = true := by simpa using hc0
    rw [ite_eq_left hc0b]
    have h := pullRequestEvent_kept s t p
    by_cases ho : State.ownsPullRequest s p.pullRequest = true
    · rw [ite_eq_left ho] at h
      rw [ite_eq_left ⟨ho, Or.inl hc0, hk⟩]
      simpa only [observedChange, hc0, ↓reduceIte] using h
    · rw [ite_eq_right ho] at h
      rw [ite_eq_right fun h' => ho h'.1]
      exact h
  · have hc0' : ¬ (p.cause == "") = true := by simpa using hc0
    rw [ite_eq_right hc0']
    have h := roundEvent_change s t p hc
    by_cases ho : State.ownsPullRequest s p.pullRequest = true ∧ (taskIndex s.tasks p.task).2 = true ∧
        snapshotSkips s p = false
    · rw [ite_eq_left ho] at h
      rw [ite_eq_left ⟨ho.1, Or.inr ho.2.1, ho.2.2⟩]
      simpa only [observedChange, hc0, ↓reduceIte] using h
    · rw [ite_eq_right ho] at h
      rw [ite_eq_right fun h' => ho ⟨h'.1, h'.2.1.resolve_left hc0, h'.2.2⟩]
      exact h

/-- GitHub reviews neither change the approval nor let the round settle. -/
theorem roundEvent_review (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : p.cause = CauseReview) :
    roundEvent s t p = (s, []) := by
  simp [roundEvent, hc, Id.run, pure]

theorem pullRequestStep_review (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : p.cause = CauseReview) :
    pullRequestStep s t p = (s, []) := by
  have hc0 : (p.cause == "") = false := by rw [hc]; decide
  simp only [pullRequestStep, hc0, Bool.false_eq_true, ↓reduceIte, roundEvent_review s t p hc]

/-- Every step has an exact approval frame; a no approval does not determine the kind of
merger mark on a review-free plan. See `tellMerger_new_merge` for the writer's necessary conditions. -/
theorem step_frame (s : State) (e : Event) : ∃ A', KeptAs ⟨A', s.pullRequest.mergerTold⟩ (step s e) := by
  by_cases hk : e.kind = EventPullRequest
  · have hs : step s e = pullRequestStep s e.«at» e.pullRequest := by
      unfold step
      simp [hk, EventPullRequest, EventReport, EventDelivered]
    rw [hs]
    by_cases hc : e.pullRequest.cause = CauseReview
    · rw [pullRequestStep_review s e.«at» e.pullRequest hc]
      exact ⟨_, rfl, fun _ => Or.inl rfl⟩
    · exact ⟨_, pullRequestStep_change s e.«at» e.pullRequest hc⟩
  · by_cases hr : e.kind = EventReport
    · have hs : step s e = report s e.«at» e.report := by simp [step, hr]
      rw [hs]
      obtain ⟨a, h, -⟩ := report_approvalKept s e.«at» e.report
      exact ⟨a, h⟩
    · exact ⟨_, step_kept_off_pull s e hk hr⟩

theorem hold_ne_merge (x y : String) : "hold" ++ "@" ++ x ≠ "merge@" ++ y := by
  intro h
  have := congrArg (fun s => s.toList.head?) h
  simp at this

/-! ## The three guarantees -/

/-- Where the task has a reviewer, a fresh merge mark requires yes. The exact writer law
also covers tasks with no reviewer, rather than attributing an inherited mark to this call. -/
theorem tellMerger_requires_approval (st : Stepping) (ti : Nat)
    (hreviewer : rolePlace (st.s.tasks.getD ti default) Reviewer ≠ 0)
    (hnew : (tellMerger st ti).s.pullRequest.mergerTold ≠ st.s.pullRequest.mergerTold)
    (hmerge : (tellMerger st ti).s.pullRequest.mergerTold = "merge@" ++ st.s.pullRequest.head) :
    (tellMerger st ti).s.pullRequest.approval.yes = true := by
  rw [tellMerger_approval]
  have h := (tellMerger_new_merge st ti ⟨hnew, hmerge⟩).1
  exact h.2.2.2.resolve_left hreviewer

/-- An open pull request supplied by the loader has a head. Intake rejects empty and malformed heads on
opened, reopened and synchronized facts; loading copies the stored `HeadSHA` unchanged.
`TestInvalidWebhookHeadsDoNotReachTheOwnPullRequest` checks all six cases against the stored row
(`head-red` removes the two guards; `head-verified` exercises the guards). -/
def LoadedOpenPullHasHead (s : State) : Prop :=
  s.pullRequest.state = PullRequestOpen → s.pullRequest.head ≠ ""

/-- Where no reviewer exists, a fresh merge mark still names the loaded open head and requires no stale steps. -/
theorem tellMerger_reviewerless_uses_loaded_head (st : Stepping) (ti : Nat)
    (_hreviewer : rolePlace (st.s.tasks.getD ti default) Reviewer = 0) (hload : LoadedOpenPullHasHead st.s)
    (hnew : (tellMerger st ti).s.pullRequest.mergerTold ≠ st.s.pullRequest.mergerTold)
    (hmerge : (tellMerger st ti).s.pullRequest.mergerTold = "merge@" ++ st.s.pullRequest.head) :
    st.s.pullRequest.state = PullRequestOpen ∧ st.s.pullRequest.head ≠ "" ∧
      (st.s.tasks.getD ti default).reruns.isEmpty = true := by
  have h := (tellMerger_new_merge st ti ⟨hnew, hmerge⟩).1
  exact ⟨h.2.1, hload h.2.1, h.2.2.1⟩

theorem step_pull (s : State) (e : Event) (hk : e.kind = EventPullRequest) :
    step s e = pullRequestStep s e.«at» e.pullRequest := by
  unfold step
  simp [hk, EventPullRequest, EventReport, EventDelivered]

private theorem observedChange_newWork (s : State) (p : PullRequestEvent) (hw : p.newWork = true) :
    observedChange s p = changed s.pullRequest p := by
  simp [observedChange, roundChanged, changedAt, hw]

/-- A forward move may recover a completed approval, bound to the prior head, not the destination. -/
def ForwardApproval (s : State) (p : PullRequestEvent) (a : Approval) : Prop :=
  let ti := (taskIndex s.tasks p.task).1
  let t := s.tasks.getD ti default
  let row := rowAt s.rows t.id (rolePlace t Reviewer) Reviewer
  p.newWork = false ∧ s.pullRequest.head ≠ p.pullRequest.head ∧ s.pullRequest.approval.yes = false ∧
    carryBlocked s ti p.pullRequest = false ∧ completionDecided row row.decision = true ∧
    row.decision.state = DecisionApproved ∧ row.decision.head = s.pullRequest.head ∧
    a = { yes := true, head := s.pullRequest.head }

private theorem observedChange_kept_or_forward (s : State) (p : PullRequestEvent) (hw : p.newWork = false) :
    observedChange s p = s.pullRequest.approval ∨ ForwardApproval s p (observedChange s p) := by
  unfold observedChange roundChanged
  split
  · exact Or.inl (changed_keeps (Or.inl hw))
  split
  · exact Or.inl (changed_keeps (Or.inl hw))
  unfold changedAt
  simp only [hw, Bool.false_eq_true, ↓reduceIte]
  split
  · rename_i hh
    unfold carriedApproval
    split
    · exact Or.inl rfl
    · rename_i hb
      have hb' : carryBlocked s (taskIndex s.tasks p.task).1 p.pullRequest = false := by simpa using hb
      split
      · rename_i hd
        have hn : s.pullRequest.approval.yes = false := by
          cases hy : s.pullRequest.approval.yes
          · rfl
          · simp [carryBlocked, hy] at hb'
        simp only [carryApproved, Bool.and_eq_true, beq_iff_eq] at hd
        exact Or.inr ⟨hw, bne_iff_ne.mp hh, hn, hb', hd.1.1, hd.1.2, hd.2, rfl⟩
      · exact Or.inl rfl
  · exact Or.inl rfl

/-- A step can only obtain a new yes from an exact taken completion or prior-head recovery. -/
def ApprovalSource (s : State) (e : Event) (a : Approval) : Prop :=
  (e.kind = EventReport ∧ Taken s e.report ∧ Case.decidesReview s e.report = true ∧
    s.pullRequest.state ≠ "" ∧ e.report.verdict = VerdictPass ∧ e.report.commit ≠ "" ∧
    e.report.commit = s.pullRequest.head ∧ a = { yes := true, head := e.report.commit }) ∨
  (e.kind = EventPullRequest ∧ e.pullRequest.cause ≠ CauseReview ∧
    ForwardApproval s e.pullRequest a)

/-- (2) R13 (v117, D7): a reset event leaves the approval reading no. -/
theorem step_reset_reads_no (s : State) (e : Event) (h : ResetEvent s e) :
    (step s e).1.pullRequest.approval.yes = false := by
  obtain ⟨hk, hf, hc, ho, hreset, hsk⟩ := h
  rw [step_pull s e hk, (pullRequestStep_change s e.«at» e.pullRequest hc).1,
    ite_eq_left ⟨ho, Or.inr hf, hsk⟩]
  have hw : e.pullRequest.newWork = true := by
    cases hw : e.pullRequest.newWork
    · simp [resetBy_change, hw] at hreset
    · rfl
  rw [observedChange_newWork _ _ hw]
  exact changed_no hreset

theorem step_yes_only_by_approving_review (s : State) (e : Event) (hno : s.pullRequest.approval.yes = false)
    (hyes : (step s e).1.pullRequest.approval.yes = true) :
    ApprovalSource s e (step s e).1.pullRequest.approval := by
  by_cases hk : e.kind = EventPullRequest
  · rw [step_pull s e hk] at hyes ⊢
    by_cases hc : e.pullRequest.cause = CauseReview
    · rw [pullRequestStep_review s e.«at» e.pullRequest hc, hno] at hyes
      cases hyes
    · rw [(pullRequestStep_change s e.«at» e.pullRequest hc).1] at hyes ⊢
      by_cases he : State.ownsPullRequest s e.pullRequest.pullRequest = true ∧
          (e.pullRequest.cause = "" ∨ (taskIndex s.tasks e.pullRequest.task).2 = true) ∧
          snapshotSkips s e.pullRequest = false
      · simp only [he, ↓reduceIte] at hyes ⊢
        cases hw : e.pullRequest.newWork
        · rcases observedChange_kept_or_forward s e.pullRequest hw with heq | hf
          · rw [heq, hno] at hyes
            cases hyes
          · exact Or.inr ⟨hk, hc, hf⟩
        · rw [observedChange_newWork _ _ hw] at hyes
          exact absurd (changed_yes hyes) (by simp [hno])
      · simp only [he, ↓reduceIte, hno] at hyes
        cases hyes
  by_cases hr : e.kind = EventReport
  · have hs : step s e = report s e.«at» e.report := by simp [step, hr]
    obtain ⟨a, hf, ha⟩ := report_approvalKept s e.«at» e.report
    rw [hs, hf.1] at hyes ⊢
    rcases ha with ha | ⟨ht, ha⟩
    · rw [ha, hno] at hyes
      cases hyes
    rw [ha] at hyes ⊢
    unfold completionApproval completionPull at hyes ⊢
    by_cases h : (Case.decidesReview s e.report && s.pullRequest.state != "" &&
        s.pullRequest.head == e.report.commit) = true
    · simp only [h, ↓reduceIte] at hyes ⊢
      simp only [Bool.and_eq_true, bne_iff_ne, beq_iff_eq] at h
      have hd := h.1.1
      by_cases hp : (e.report.verdict == VerdictPass) = true
      · simp only [hp, ↓reduceIte]
        have reviews : Case.reviews s e.report = true := by
          unfold Case.decidesReview at hd
          exact (Bool.and_eq_true.mp (Bool.and_eq_true.mp hd).1).1
        have hgate := (review_gate_clear ht.2).1
        unfold Case.reviewGate reviewAdmission at hgate
        simp only [reviews, ↓reduceIte] at hgate
        have commit : e.report.commit ≠ "" := by
          intro hcommit
          unfold reviewRefusal at hgate
          simp only [hcommit, beq_self_eq_true, ↓reduceIte] at hgate
          repeat' split at hgate
          all_goals contradiction
        exact Or.inl ⟨hr, ht, hd, h.1.2, beq_iff_eq.mp hp, commit, h.2.symm, rfl⟩
      · simp only [hp, ↓reduceIte] at hyes
        cases hyes
    · simp only [h, ↓reduceIte, hno] at hyes
      cases hyes
  · rw [step_approval_kept_off_pull s e hk hr, hno] at hyes
    cases hyes

/-- A change with no new work keeps the entire approval unless it recovers a prior-head completion. -/
theorem step_merge_of_main_keeps (s : State) (e : Event) (hk : e.kind = EventPullRequest)
    (hc : e.pullRequest.cause ≠ CauseReview) (hw : e.pullRequest.newWork = false) :
    (step s e).1.pullRequest.approval = s.pullRequest.approval ∨
      ForwardApproval s e.pullRequest (step s e).1.pullRequest.approval := by
  rw [step_pull s e hk, (pullRequestStep_change s e.«at» e.pullRequest hc).1]
  split
  · exact observedChange_kept_or_forward s e.pullRequest hw
  · exact Or.inl rfl

/-- An existing yes at the exact approved commit survives a return to it, including a non-forward move. -/
theorem step_return_to_approved_head_keeps (s : State) (e : Event) (hk : e.kind = EventPullRequest)
    (hc : e.pullRequest.cause ≠ CauseReview) (hy : s.pullRequest.approval.yes = true)
    (hb : s.pullRequest.approval.head ≠ "") (hh : e.pullRequest.pullRequest.head = s.pullRequest.approval.head) :
    (step s e).1.pullRequest.approval = s.pullRequest.approval := by
  cases hw : e.pullRequest.newWork
  · rcases step_merge_of_main_keeps s e hk hc hw with h | h
    · exact h
    · exact absurd h.2.2.1 (by simp [hy])
  · rw [step_pull s e hk, (pullRequestStep_change s e.«at» e.pullRequest hc).1]
    split
    · rw [observedChange_newWork _ _ hw]
      simp [changed, resetBy_change_at_approved_head _ _ _ hy hb hh]
    · rfl

/-- (3) R13 (v117, D7): a change that leaves the head where it was, a change of the base branch, leaves the approval as
it was. -/
theorem step_base_change_keeps (s : State) (e : Event) (hk : e.kind = EventPullRequest)
    (hc : e.pullRequest.cause ≠ CauseReview) (hh : e.pullRequest.pullRequest.head = s.pullRequest.head) :
    (step s e).1.pullRequest.approval = s.pullRequest.approval := by
  rw [step_pull s e hk, (pullRequestStep_change s e.«at» e.pullRequest hc).1]
  split
  · have hg := changed_keeps (p := e.pullRequest) (Or.inr hh)
    simp [observedChange, roundChanged, changedAt, hg, hh]
  · rfl

end Workflow.ApprovalBool
