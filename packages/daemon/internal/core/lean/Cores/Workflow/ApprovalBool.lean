import Cores.Workflow.ApprovalKept
import Cores.Workflow.PullRequestRules

/-!
# The approval is yes or no: what one step of the copy does to it

INFRA-3570 spec v117, R13, with the owner's answer to D7 (INFRA-3570 ask cb294037, 2026-12-19 00:48:34Z; LEGION
00:52:59Z): the approval of a task's own pull request is yes or no. Only a review that decides and approves the head of
the task's own pull request sets yes; the reset events of `resetBy` (a new commit that is no merge of main, a dismissal,
a request for changes) set no when they happen; a change of base resets nothing, and a merge of main never resets. The
merger is told merge only where the approval reads yes and no stale step runs again (`tellMerger`).

Three guarantees, each over the copy's whole `step`, at every state and every event:

1. `step_merges_only_on_yes`: a step that newly tells the merger to merge a head leaves the approval reading yes.
2. `step_reset_reads_no`: a reset event (`ResetEvent`: a change of the task's own pull request that `resetBy` names, a
   dismissal of a review of it, a request for changes that decides, R27) leaves the approval reading no; and
   `step_yes_only_by_approving_review`: an approval that reads no reads yes after a step only where the step's event is a
   review that approves the head of the task's pull request. Together: after a reset the approval stays no until such a
   review.
3. `step_merge_of_main_keeps` and `step_base_change_keeps`: a change with no new work (a merge of main, extra edits
   included) and a change that leaves the head where it was (a change of base) leave the approval as it was.

The proofs walk the step with `ApprovalKept`'s frame `Ak`: every function but the approval's writers keeps the
approval, and where it reads no, the merger is told only to hold. The writers are read here: `gatePull` (the gate's own
event), `changeOn` with `resetOn`, and `reviewOn` with `resetOn` and `startApproval`.

`Faults/ApprovalBool.lean` plants five faults, each refuted with a control; `Witnesses/ApprovalBool.lean` holds the
table of `resetBy`.
-/

namespace Workflow.ApprovalBool

open Workflow

set_option linter.unusedSimpArgs false

/-! ## The definitions' facts -/

theorem approval_ext {a b : Approval} (h : a.yes = b.yes) : a = b := by
  cases a; cases b; cases h; rfl

theorem resetBy_change (o n : PullRequest) (w : Bool) :
    resetBy (.change o n w) =
      if (w && n.head != o.head) = true then
        some ("a new commit that is no merge of main: a change of the task's work, a rebase or a force-push", true)
      else none := rfl

/-- A change resets only where the event carries new work at a new head. -/
theorem resetBy_change_isSome (o n : PullRequest) (w : Bool) :
    (resetBy (.change o n w)).isSome = (w && n.head != o.head) := by
  rw [resetBy_change]
  cases (w && n.head != o.head) <;> rfl

theorem resetBy_review_isSome (rv : Review) :
    (resetBy (.review rv)).isSome = (rv.state == "dismissed" || rv.state == DecisionChangesRequested) := by
  unfold resetBy
  by_cases h1 : rv.state = "dismissed"
  · simp [h1]
  · by_cases h2 : rv.state = DecisionChangesRequested
    · simp [h1, h2, DecisionChangesRequested]
    · have h2' : ¬ rv.state = "changes_requested" := h2
      simp [h1, h2', DecisionChangesRequested]

/-- The approval the gate's own event and a change of the task's own pull request leave: the state's, set to no where
it read yes and the event carries new work at a new head. -/
def changed (old : PullRequest) (p : PullRequestEvent) : Approval :=
  if (old.approval.yes && p.newWork && p.pullRequest.head != old.head) = true then { yes := false } else old.approval

theorem gatePull_approval (old : PullRequest) (p : PullRequestEvent) :
    (gatePull old p).approval = changed old p := by
  unfold gatePull changed
  dsimp only
  rw [resetBy_change]
  cases hw : p.newWork <;> cases hh : (p.pullRequest.head != old.head) <;> cases hy : old.approval.yes <;>
    simp [hw, hh, hy]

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
  rcases h with h | h <;> simp [h]

/-- A reset event leaves no. -/
theorem changed_no {old : PullRequest} {p : PullRequestEvent}
    (h : (resetBy (.change old p.pullRequest p.newWork)).isSome = true) : (changed old p).yes = false := by
  rw [resetBy_change_isSome] at h
  unfold changed
  cases hy : old.approval.yes
  · simp [hy]
  · simp [hy, h]

/-! ## The writers, in the frame -/

/-- A stepping whose approval is `a` and whose mark is `m0` keeps the frame `⟨a, m0⟩`. -/
theorem ak_exact {st : Stepping} {a : Approval} {m0 : String} (ha : st.s.pullRequest.approval = a)
    (hm : st.s.pullRequest.mergerTold = m0) : Ak ⟨a, m0⟩ st :=
  ⟨ha, fun _ => Or.inl hm⟩

/-- `resetApproval` leaves no where the approval read yes, else the approval as it was; a stepping whose mark is `m0`
or a hold keeps the frame of what it leaves, whether or not the task stands at its merge (Go 095e77b9). -/
theorem resetApproval_frame (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool)
    {m0 : String} (hm : HoldOr m0 st.s.pullRequest.mergerTold) :
    Ak ⟨if st.s.pullRequest.approval.yes = true then { yes := false } else st.s.pullRequest.approval, m0⟩
      (resetApproval st ti why stale newCommit) := by
  unfold resetApproval
  by_cases hy : st.s.pullRequest.approval.yes = true
  · simp only [hy, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    have h0 : Ak ⟨{ yes := false }, m0⟩
        { st with s.pullRequest.approval.yes := false, s.pullRequest.resetWhy := why } := ⟨rfl, fun _ => hm⟩
    split
    · exact Ak.rerunAgain h0
    · exact h0
  · have hn : st.s.pullRequest.approval.yes = false := by simpa using hy
    simp only [hn, Bool.not_false, ↓reduceIte, Bool.false_eq_true]
    exact ⟨rfl, fun _ => hm⟩

theorem resetApproval_no_frame (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool)
    {m0 : String} (hm : HoldOr m0 st.s.pullRequest.mergerTold) :
    ∃ A', Ak ⟨A', m0⟩ (resetApproval st ti why stale newCommit) ∧ A'.yes = false := by
  refine ⟨_, resetApproval_frame st ti why stale newCommit hm, ?_⟩
  by_cases hy : st.s.pullRequest.approval.yes = true
  · simp [hy]
  · simp [hy]

/-- `resetOn` of a reset event leaves no: it resets an approval that reads yes, and where it reads no a new commit at
the merge runs the stale steps again (`rerunAgain`), keeping it; of another event, the stepping as it was. -/
theorem resetOn_frame (st : Stepping) (ti : Nat) (x : OwnEvent) {m0 : String}
    (hm : HoldOr m0 st.s.pullRequest.mergerTold) :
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
    (hm : HoldOr m0 st.s.pullRequest.mergerTold) :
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

/-- The reset events of R13 (v117, the owner's answer to D7) as an event of the copy carries them, for a task of the
state: a change of the task's own pull request that `resetBy` names (new work at a new head), no fact only the review
round reads of a task whose round neither stands nor is held (`roundSkips`: `roundEvent` changes nothing there); a
dismissal of a review of it; a request for changes of it that decides (R27). -/
def ResetEvent (s : State) (e : Event) : Prop :=
  e.kind = EventPullRequest ∧ (taskIndex s.tasks e.pullRequest.task).2 = true ∧
  ((e.pullRequest.cause ≠ CauseReview ∧ State.ownsPullRequest s e.pullRequest.pullRequest = true ∧
      (resetBy (.change s.pullRequest e.pullRequest.pullRequest e.pullRequest.newWork)).isSome = true ∧
      roundSkips s e.pullRequest = false) ∨
    (e.pullRequest.cause = CauseReview ∧ OwnReview s e.pullRequest.review ∧
      (e.pullRequest.review.state = "dismissed" ∧ e.pullRequest.review.id ≠ 0 ∨
        e.pullRequest.review.state = DecisionChangesRequested ∧
          Decides s (taskIndex s.tasks e.pullRequest.task).1 e.pullRequest.review)))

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

/-- `resetOn` of the change of the task's own pull request from `old` to the stepping's: the approval reads no where it
read yes and the change carries new work at a new head, else as it was. -/
theorem resetOn_change_frame (X : Stepping) (ti : Nat) (old : PullRequest) (w : Bool) {m0 : String}
    (hm : HoldOr m0 X.s.pullRequest.mergerTold) (ha : X.s.pullRequest.approval = old.approval) :
    Ak ⟨if (old.approval.yes && w && X.s.pullRequest.head != old.head) = true then { yes := false } else old.approval,
      m0⟩ (resetOn X ti (.change old X.s.pullRequest w)) := by
  unfold resetOn
  rw [resetBy_change]
  by_cases hc : (w && X.s.pullRequest.head != old.head) = true
  · simp only [hc, ↓reduceIte]
    have hrerun : ∀ (c : Bool), Ak ⟨old.approval, m0⟩
        (if c = true then rerunAgain X ti X.s.pullRequest.resetWhy (stalePlaces X.s (X.s.tasks.getD ti default) true)
          true else X) := by
      intro c
      split
      · exact Ak.rerunAgain (show Ak ⟨old.approval, m0⟩ X from ⟨ha, fun _ => hm⟩)
      · exact ⟨ha, fun _ => hm⟩
    cases hy : old.approval.yes
    · have hx : X.s.pullRequest.approval.yes = false := by rw [ha]; exact hy
      simp only [hx, Bool.false_and, Bool.false_eq_true, ↓reduceIte, Bool.not_false]
      exact hrerun _
    · have hx : X.s.pullRequest.approval.yes = true := by rw [ha]; exact hy
      have hif : (true && w && X.s.pullRequest.head != old.head) = true := by
        rw [Bool.true_and]; exact hc
      have h := resetApproval_frame X ti
        "a new commit that is no merge of main: a change of the task's work, a rebase or a force-push"
        (stalePlaces X.s (X.s.tasks.getD ti default) true) true hm
      simp only [hx, ↓reduceIte] at h
      simp only [hx, hif, ↓reduceIte]
      exact h
  · have hc' : (w && X.s.pullRequest.head != old.head) = false := by simpa using hc
    simp only [hc', Bool.false_eq_true, ↓reduceIte]
    have hf : (old.approval.yes && w && X.s.pullRequest.head != old.head) = false := by
      rw [Bool.and_assoc, hc', Bool.and_false]
    simp only [hf, Bool.false_eq_true, ↓reduceIte]
    exact ⟨ha, fun _ => hm⟩

/-- A change of a pull request (any cause but a review): the approval `changed` leaves on the task's own pull request
where the event reaches it, else the approval as it was; the merger's mark is the input's or a hold where it reads no. -/
theorem changeOn_frame (st : Stepping) (ti : Nat) (p : PullRequestEvent) {m0 : String}
    (hm : HoldOr m0 st.s.pullRequest.mergerTold) :
    Ak ⟨if State.ownsPullRequest st.s p.pullRequest = true then changed st.s.pullRequest p
      else st.s.pullRequest.approval, m0⟩
      (changeOn st ti p) := by
  unfold changeOn
  simp only [Id.run, id_pure, id_bind, id_run]
  split
  · apply Ak.tellMerger
    exact resetOn_change_frame _ ti st.s.pullRequest p.newWork hm rfl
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

/-- The widened event of a change (any cause but a review, `roundEvent`) that the round's guard does not skip
(`roundSkips`): the gate's own event at implementing, else `changeOn` and the round's settle. -/
theorem roundEvent_change_read (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : p.cause ≠ CauseReview)
    (hk : roundSkips s p = false) :
    KeptAs ⟨if State.ownsPullRequest s p.pullRequest = true ∧ (taskIndex s.tasks p.task).2 = true then
        changed s.pullRequest p else s.pullRequest.approval, s.pullRequest.mergerTold⟩ (roundEvent s t p) := by
  have hcb : (p.cause == CauseReview) = false := by simpa using hc
  unfold roundSkips at hk
  unfold roundEvent
  cases hx : taskIndex s.tasks p.task with
  | mk ti found =>
    simp only [hx] at hk
    cases found
    · simp only [Bool.not_false, ↓reduceIte, Id.run, id_pure, id_run, Bool.false_eq_true, and_false]
      exact ⟨rfl, fun _ => Or.inl rfl⟩
    · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, Id.run, id_pure, id_bind, id_run, hcb, hk,
        bne_iff_ne, ne_eq, and_true, Bool.and_true]
      by_cases hs : (standing (s.tasks.getD ti default) == Implementing && p.cause != CauseReview) = true
      · simp only [hs, ↓reduceIte]
        exact pullRequestEvent_kept s t p
      · simp only [hs, ↓reduceIte, Bool.false_eq_true]
        have h := changeOn_frame { s, effects := [], «at» := t } ti p (m0 := s.pullRequest.mergerTold) (Or.inl rfl)
        exact keptAs_of (ak_ite h (Ak.roundAfter h))

/-- The widened event of a change (any cause but a review, `roundEvent`): nothing where the round's guard skips it
(`roundSkips`, a fact only the round reads where no round stands or is held), else `roundEvent_change_read`. Restated
for Go 8b3e3a2f (old form: the condition `owns ∧ found`). -/
theorem roundEvent_change (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : p.cause ≠ CauseReview) :
    KeptAs ⟨if State.ownsPullRequest s p.pullRequest = true ∧ (taskIndex s.tasks p.task).2 = true ∧
        roundSkips s p = false then changed s.pullRequest p else s.pullRequest.approval, s.pullRequest.mergerTold⟩
      (roundEvent s t p) := by
  cases hk : roundSkips s p
  · have h := roundEvent_change_read s t p hc hk
    by_cases ho : State.ownsPullRequest s p.pullRequest = true ∧ (taskIndex s.tasks p.task).2 = true
    · rw [ite_eq_left ho] at h
      rw [ite_eq_left ⟨ho.1, ho.2, rfl⟩]
      exact h
    · rw [ite_eq_right ho] at h
      rw [ite_eq_right fun h' => ho ⟨h'.1, h'.2.1⟩]
      exact h
  · rw [roundEvent_skips hk, ite_eq_right fun h' => Bool.noConfusion h'.2.2]
    exact ⟨rfl, fun _ => Or.inl rfl⟩

/-- The output of a change of a pull request as the frame reads it. Restated for Go 8b3e3a2f (old form: the condition
`owns ∧ (cause = "" ∨ found)`): a fact only the round reads where no round stands or is held changes nothing. -/
theorem pullRequestStep_change (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : p.cause ≠ CauseReview) :
    KeptAs ⟨if State.ownsPullRequest s p.pullRequest = true ∧ (p.cause = "" ∨ (taskIndex s.tasks p.task).2 = true) ∧
        roundSkips s p = false then changed s.pullRequest p else s.pullRequest.approval, s.pullRequest.mergerTold⟩
      (pullRequestStep s t p) := by
  unfold pullRequestStep
  by_cases hc0 : p.cause = ""
  · have hk : roundSkips s p = false := by
      unfold roundSkips
      rw [hc0, roundOnly_gate, Bool.false_and, Bool.false_and]
    have hc0b : (p.cause == "") = true := by simpa using hc0
    rw [ite_eq_left hc0b]
    have h := pullRequestEvent_kept s t p
    by_cases ho : State.ownsPullRequest s p.pullRequest = true
    · rw [ite_eq_left ho] at h
      rw [ite_eq_left ⟨ho, Or.inl hc0, hk⟩]
      exact h
    · rw [ite_eq_right ho] at h
      rw [ite_eq_right fun h' => ho h'.1]
      exact h
  · have hc0' : ¬ (p.cause == "") = true := by simpa using hc0
    rw [ite_eq_right hc0']
    have h := roundEvent_change s t p hc
    by_cases ho : State.ownsPullRequest s p.pullRequest = true ∧ (taskIndex s.tasks p.task).2 = true ∧
        roundSkips s p = false
    · rw [ite_eq_left ho] at h
      rw [ite_eq_left ⟨ho.1, Or.inr ho.2.1, ho.2.2⟩]
      exact h
    · rw [ite_eq_right ho] at h
      rw [ite_eq_right fun h' => ho ⟨h'.1, h'.2.1.resolve_left hc0, h'.2.2⟩]
      exact h

/-- The widened event of a review: `reviewOn` and the round's settle, where the event names a task. -/
theorem roundEvent_review (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : p.cause = CauseReview) :
    (taskIndex s.tasks p.task).2 = false ∧ roundEvent s t p = (s, []) ∨
      (taskIndex s.tasks p.task).2 = true ∧ ∃ X : Stepping,
        (roundEvent s t p).1 = X.s ∧
        ∀ A : Frame, Ak A (reviewOn { s, effects := [], «at» := t } (taskIndex s.tasks p.task).1 p.review) → Ak A X := by
  unfold roundEvent
  cases hx : taskIndex s.tasks p.task with
  | mk ti found =>
    cases found
    · left
      simp only [Bool.not_false, ↓reduceIte, Id.run, id_pure, id_run]
      exact ⟨trivial, by first | trivial | rfl⟩
    · right
      simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, Id.run, id_pure, id_bind, id_run, hc,
        roundOnly_review, Bool.false_and, bne_self_eq_false, Bool.and_false, beq_self_eq_true]
      refine ⟨trivial, _, rfl, fun A h => ?_⟩
      exact ak_ite h (Ak.roundAfter h)

theorem pullRequestStep_review (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : p.cause = CauseReview) :
    ∃ A', KeptAs ⟨A', s.pullRequest.mergerTold⟩ (pullRequestStep s t p) ∧
      (A'.yes = true → s.pullRequest.approval.yes = true ∨
        p.review.state = DecisionApproved ∧ p.review.head ≠ "" ∧ p.review.head = s.pullRequest.head) := by
  have hc0 : (p.cause == "") = false := by rw [hc]; decide
  unfold pullRequestStep
  simp only [hc0, Bool.false_eq_true, ↓reduceIte]
  rcases roundEvent_review s t p hc with ⟨-, he⟩ | ⟨-, X, hX, hA⟩
  · rw [he]
    exact ⟨_, ⟨rfl, fun _ => Or.inl rfl⟩, fun h => Or.inl h⟩
  · obtain ⟨A', hR, himp⟩ := reviewOn_frame { s, effects := [], «at» := t } (taskIndex s.tasks p.task).1 p.review
      (m0 := s.pullRequest.mergerTold) rfl
    have hK := hA _ hR
    exact ⟨A', by unfold KeptAs; rw [hX]; exact hK, himp⟩

/-- Every step leaves an approval `A'` of the frame of the step's input's mark: where it reads no, the merger was told
only to hold. -/
theorem step_frame (s : State) (e : Event) : ∃ A', KeptAs ⟨A', s.pullRequest.mergerTold⟩ (step s e) := by
  by_cases hk : e.kind = EventPullRequest
  · have hs : step s e = pullRequestStep s e.«at» e.pullRequest := by
      unfold step
      simp [hk, EventPullRequest, EventReport, EventDelivered]
    rw [hs]
    by_cases hc : e.pullRequest.cause = CauseReview
    · obtain ⟨A', h, -⟩ := pullRequestStep_review s e.«at» e.pullRequest hc
      exact ⟨A', h⟩
    · exact ⟨_, pullRequestStep_change s e.«at» e.pullRequest hc⟩
  · exact ⟨_, step_kept_off_pull s e hk⟩

theorem hold_ne_merge (x y : String) : "hold" ++ "@" ++ x ≠ "merge@" ++ y := by
  intro h
  have := congrArg (fun s => s.toList.head?) h
  simp at this

/-! ## The three guarantees -/

/-- (1) INFRA-3570 spec v117, R13 and A8: a merge of a head happens only when the approval reads yes. A step that newly
tells the merger to merge the head leaves the approval reading yes. -/
theorem step_merges_only_on_yes (s : State) (e : Event)
    (hnew : (step s e).1.pullRequest.mergerTold ≠ s.pullRequest.mergerTold)
    (hmerge : (step s e).1.pullRequest.mergerTold = "merge@" ++ (step s e).1.pullRequest.head) :
    (step s e).1.pullRequest.approval.yes = true := by
  obtain ⟨A', ha, hm⟩ := step_frame s e
  rw [ha]
  cases hy : A'.yes
  · rcases hm hy with h | ⟨h, hh⟩
    · exact absurd h hnew
    · rw [hmerge] at hh
      exact absurd hh.symm (hold_ne_merge _ _)
  · rfl

theorem step_pull (s : State) (e : Event) (hk : e.kind = EventPullRequest) :
    step s e = pullRequestStep s e.«at» e.pullRequest := by
  unfold step
  simp [hk, EventPullRequest, EventReport, EventDelivered]

/-- (2) R13 (v117, D7): a reset event leaves the approval reading no. -/
theorem step_reset_reads_no (s : State) (e : Event) (h : ResetEvent s e) :
    (step s e).1.pullRequest.approval.yes = false := by
  obtain ⟨hk, hf, hr⟩ := h
  rw [step_pull s e hk]
  rcases hr with ⟨hc, ho, hreset, hsk⟩ | ⟨hc, ho, hrv⟩
  · rw [(pullRequestStep_change s e.«at» e.pullRequest hc).1]
    rw [ite_eq_left ⟨ho, Or.inr hf, hsk⟩]
    exact changed_no hreset
  · have hc0 : (e.pullRequest.cause == "") = false := by rw [hc]; decide
    unfold pullRequestStep
    simp only [hc0, Bool.false_eq_true, ↓reduceIte]
    rcases roundEvent_review s e.«at» e.pullRequest hc with ⟨hnf, -⟩ | ⟨-, X, hX, hA⟩
    · rw [hf] at hnf; cases hnf
    · have hR := reviewOn_reset s e.«at» _ e.pullRequest.review ho hrv
      have hK := hA ⟨_, _⟩ (ak_exact rfl rfl)
      rw [hX, hK.1]
      exact hR

/-- A raw GitHub review does not write approval. -/
theorem step_raw_review_keeps_approval (s : State) (e : Event) (hk : e.kind = EventPullRequest)
    (hr : e.pullRequest.cause = CauseReview) :
    (step s e).1.pullRequest.approval = s.pullRequest.approval := by
  rw [step_raw_review s e hk hr]

private theorem taken_review_commit_nonempty {s : State} {r : Report} (taken : Taken s r)
    (decides : Case.decidesReview s r = true) : r.commit ≠ "" := by
  have reviews : Case.reviews s r = true := (Bool.and_eq_true.mp decides).1
  have gate := (review_gate_clear taken.2).1
  intro missing
  unfold Case.reviewGate reviewAdmission at gate
  simp only [reviews, ↓reduceIte, reviewRefusal, missing, beq_self_eq_true] at gate
  repeat' split at gate <;> cases gate

/-- A forward observation can recover only an approval backed at the previously observed head. -/
def ForwardApprovalSource (s : State) (p : PullRequestEvent) (approval : Approval) : Prop :=
  let task := s.tasks.getD (taskIndex s.tasks p.task).1 default
  let row := rowAt s.rows task.id (rolePlace task Reviewer) Reviewer
  p.newWork = false ∧ s.pullRequest.head ≠ p.pullRequest.head ∧
    completionApproves row s.pullRequest.head = true ∧
    approval = { yes := true, head := s.pullRequest.head }

/-- A new approval comes from a taken report at the owned head or a prior-head recovery. -/
def ApprovalSource (s : State) (e : Event) (approval : Approval) : Prop :=
  (e.kind = EventReport ∧ Taken s e.report ∧ Case.decidesReview s e.report = true ∧
    s.pullRequest.state ≠ "" ∧ s.pullRequest.task = (Case.task s e.report).id ∧
    e.report.verdict = VerdictPass ∧ e.report.commit ≠ "" ∧ e.report.commit = s.pullRequest.head ∧
    approval = { yes := true, head := e.report.commit }) ∨
  (e.kind = EventPullRequest ∧ e.pullRequest.cause ≠ CauseReview ∧
    ForwardApprovalSource s e.pullRequest approval)

private theorem completionPull_approval_source (decides : Bool) (pr : PullRequest) (task : String) (r : Report)
    (old : pr.approval.yes = false) (new : (completionPull decides pr task r).approval.yes = true) :
    decides = true ∧ pr.state ≠ "" ∧ pr.task = task ∧ pr.head = r.commit ∧ r.verdict = VerdictPass ∧
      (completionPull decides pr task r).approval = { yes := true, head := r.commit } := by
  unfold completionPull at new ⊢
  by_cases h : (decides && pr.state != "" && pr.task == task && pr.head == r.commit) = true
  · have hOwned : ((decides = true ∧ pr.state ≠ "") ∧ pr.task = task) ∧ pr.head = r.commit := by
      simpa only [Bool.and_eq_true, bne_iff_ne, beq_iff_eq] using h
    obtain ⟨⟨⟨hd, hs⟩, ht⟩, hh⟩ := hOwned
    by_cases hv : (r.verdict == VerdictPass) = true
    · exact ⟨hd, hs, ht, hh, beq_iff_eq.mp hv, by simp only [h, hv, ↓reduceIte]⟩
    · simp only [h, hv, ↓reduceIte] at new
      contradiction
  · simp only [h, ↓reduceIte, old] at new
    contradiction

private theorem carryLegacyApproval_source (st : Stepping) (ti : Nat) (head : String) (discarded : Bool) :
    let task := st.s.tasks.getD ti default
    let row := rowAt st.s.rows task.id (rolePlace task Reviewer) Reviewer
    let approval := (carryLegacyApproval st ti head discarded).s.pullRequest.approval
    approval = st.s.pullRequest.approval ∨
      completionApproves row head = true ∧ approval = { yes := true, head } := by
  have rerunKeeps (x : Stepping) (why : String) (places : List Int64) (fresh : Bool) :
      (rerunAgain x ti why places fresh).s.pullRequest.approval = x.s.pullRequest.approval :=
    (Ak.rerunAgain (ak_exact (st := x) rfl rfl)).1
  let t := st.s.tasks.getD ti default
  have reviewPlace {p : Int64} (hp : p ≠ 0) (h : (legacyReviewPlace t (mergePlace t)).1 = p) :
      p = rolePlace t Reviewer := by
    unfold legacyReviewPlace at h
    dsimp only at h
    split at h
    · exact (hp h.symm).elim
    · exact h.symm
  change _ = _ ∨ completionApproves (rowAt st.s.rows t.id (rolePlace t Reviewer) Reviewer) head = true ∧ _
  unfold carryLegacyApproval markApprovalRerunUnavailable
  dsimp only [Id.run, pure, bind]
  rcases h : legacyReviewPlace t (mergePlace t) with ⟨place, eligible⟩
  simp only [show st.s.tasks.getD ti default = t from rfl, h, apply_ite Stepping.s,
    apply_ite State.pullRequest, apply_ite PullRequest.approval, rerunKeeps, ite_self]
  repeat' split
  all_goals first
    | exact Or.inl rfl
    | (refine Or.inr ⟨?_, rfl⟩
       have hp : place ≠ 0 := by
         intro hz
         simp_all [hz]
       have hcheck : completionApproves (rowAt st.s.rows t.id place Reviewer) head = true := by assumption
       have hkey := reviewPlace hp (congrArg Prod.fst h)
       simpa only [hkey] using hcheck)

private theorem resetOn_keeps_no (st : Stepping) (ti : Nat) (event : OwnEvent)
    (old : st.s.pullRequest.approval.yes = false) : (resetOn st ti event).s.pullRequest.approval.yes = false := by
  obtain ⟨a, frame, yes, no⟩ := resetOn_frame st ti event (m0 := st.s.pullRequest.mergerTold) (Or.inl rfl)
  rw [frame.1]
  cases h : (resetBy event).isSome
  · rw [no h]
    exact old
  · exact yes h

private theorem changeOn_new_yes (st : Stepping) (p : PullRequestEvent)
    (old : st.s.pullRequest.approval.yes = false)
    (new : (changeOn st (taskIndex st.s.tasks p.task).1 p).s.pullRequest.approval.yes = true) :
    ForwardApprovalSource st.s p (changeOn st (taskIndex st.s.tasks p.task).1 p).s.pullRequest.approval := by
  let ti := (taskIndex st.s.tasks p.task).1
  let t := st.s.tasks.getD ti default
  have discard : discardUnbackedApproval st t = (false, st) := by
    unfold discardUnbackedApproval
    dsimp only
    simp only [old, Bool.not_false, Bool.or_true, Bool.true_or, ↓reduceIte]
  unfold changeOn at new ⊢
  dsimp only [Id.run, pure, bind] at new ⊢
  by_cases own : (taskOwnsApproval t p.pullRequest && st.s.pullRequest.task == t.id &&
      st.s.ownsPullRequest p.pullRequest) = true
  · simp only [own, ↓reduceIte, discard, ite_self, tellMergerApproval_approval,
      Bool.false_or] at new ⊢
    by_cases moved : (st.s.pullRequest.head != p.pullRequest.head) = true
    · cases work : p.newWork
      · simp only [work, moved, Bool.not_false, Bool.false_and, Bool.true_and, ↓reduceIte] at new ⊢
        let observed : Stepping := { st with s.pullRequest := { p.pullRequest with
          approval := st.s.pullRequest.approval, resetWhy := st.s.pullRequest.resetWhy,
          mergerTold := st.s.pullRequest.mergerTold, seenAt := st.s.pullRequest.seenAt, seenId := st.s.pullRequest.seenId } }
        rcases carryLegacyApproval_source observed ti st.s.pullRequest.head false with h | ⟨hrow, happroval⟩
        · have hy := congrArg Approval.yes h
          change (carryLegacyApproval observed ti st.s.pullRequest.head false).s.pullRequest.approval.yes =
            st.s.pullRequest.approval.yes at hy
          rw [new, old] at hy
          contradiction
        · exact ⟨rfl, bne_iff_ne.mp moved, hrow, happroval⟩
      · simp only [work, moved, Bool.not_true, Bool.and_false, Bool.true_and, ↓reduceIte,
          Bool.false_eq_true] at new
        have hn := resetOn_keeps_no { st with s.pullRequest := { p.pullRequest with
          approval := st.s.pullRequest.approval, resetWhy := st.s.pullRequest.resetWhy,
          mergerTold := st.s.pullRequest.mergerTold, seenAt := st.s.pullRequest.seenAt, seenId := st.s.pullRequest.seenId } }
          ti _ old
        rw [new] at hn
        contradiction
    · have hm : (st.s.pullRequest.head != p.pullRequest.head) = false := Bool.eq_false_iff.mpr moved
      simp only [hm, Bool.and_false, Bool.false_and, Bool.false_eq_true, ↓reduceIte, old] at new
  · simp only [own, ↓reduceIte] at new
    split at new <;> simp [old] at new

/-- (2) R13 (v117, D7): an approval that reads no reads yes after a step only where the step's event is a review that
approves the head of the task's pull request. With `step_reset_reads_no`: after a reset event the approval stays no until
such a review. -/
theorem step_yes_only_by_approving_review (s : State) (e : Event) (hno : s.pullRequest.approval.yes = false)
    (hyes : (step s e).1.pullRequest.approval.yes = true) :
    e.kind = EventPullRequest ∧ e.pullRequest.cause = CauseReview ∧
      e.pullRequest.review.state = DecisionApproved ∧ e.pullRequest.review.head ≠ "" ∧
      e.pullRequest.review.head = s.pullRequest.head := by
  by_cases hk : e.kind = EventPullRequest
  · rw [step_pull s e hk] at hyes
    by_cases hc : e.pullRequest.cause = CauseReview
    · obtain ⟨A', hK, himp⟩ := pullRequestStep_review s e.«at» e.pullRequest hc
      rw [hK.1] at hyes
      rcases himp hyes with h | ⟨h1, h2, h3⟩
      · rw [hno] at h; cases h
      · exact ⟨hk, hc, h1, h2, h3⟩
    · rw [(pullRequestStep_change s e.«at» e.pullRequest hc).1] at hyes
      split at hyes
      · rw [changed_yes hyes] at hno; cases hno
      · rw [hno] at hyes; cases hyes
  · rw [step_approval_kept_off_pull s e hk, hno] at hyes
    cases hyes

/-- (3) R13 (v117, D7): a change with no new work, a merge of main extra edits included, leaves the approval as it was.
-/
theorem step_merge_of_main_keeps (s : State) (e : Event) (hk : e.kind = EventPullRequest)
    (hc : e.pullRequest.cause ≠ CauseReview) (hw : e.pullRequest.newWork = false) :
    (step s e).1.pullRequest.approval = s.pullRequest.approval := by
  rw [step_pull s e hk, (pullRequestStep_change s e.«at» e.pullRequest hc).1]
  split
  · exact changed_keeps (Or.inl hw)
  · rfl

/-- (3) R13 (v117, D7): a change that leaves the head where it was, a change of the base branch, leaves the approval as
it was. -/
theorem step_base_change_keeps (s : State) (e : Event) (hk : e.kind = EventPullRequest)
    (hc : e.pullRequest.cause ≠ CauseReview) (hh : e.pullRequest.pullRequest.head = s.pullRequest.head) :
    (step s e).1.pullRequest.approval = s.pullRequest.approval := by
  rw [step_pull s e hk, (pullRequestStep_change s e.«at» e.pullRequest hc).1]
  split
  · exact changed_keeps (Or.inr hh)
  · rfl

end Workflow.ApprovalBool
