import Lean.Meta.Tactic.Simp.Simproc
import Lean.Elab.Tactic.ElabTerm
import Cores.Workflow.PullRequestRules
import Cores.Workflow.RoundRules
import Cores.Workflow.Rows.EnterExact

/-!
# The review round's guarantees (INFRA-6532 S3)

Five guarantees of the review round, the approval and the steps that run again at the merge, each a `def … : Prop` over
a step function or a function of the copy, stated from INFRA-3570 spec v109 (R7, R13, R27) and LEGION's decisions
(dispatch://INFRA-3570/comment/c09f8419-5c62-4204-981c-4a1ccdb21606: Q1-Q9 at 2026-12-17 22:40Z, N1-N11 at 23:05Z; the
reruns at the merge at 23:31Z, points 1-4; N1 and N4 as decided at 2026-12-18 07:39Z), each proved of the copy. Each
has a planted fault that puts back the rule before it, refuted, in `Faults/Round*.lean` (INFRA-6532 R12), on the
states of `Witnesses/Round.lean`.

- G1 `StepEarlierRunDecidesNothing` (`step_earlier_run_decides_nothing`): a review of an earlier run decides nothing.
- G2 `MergeOnlyOnYes`, `ChangeResetReadsNo`, `ChangeKeeps` (`tellMerger_merges_only_on_yes`,
  `changeOn_reset_reads_no`, `changeOn_no_reset_keeps`): the approval is yes or no (INFRA-3570 spec v117, R13, with the
  owner's answer to D7, as S3's Go c2101c3a reads it): the merger merges only on yes, or on a line with no reviewer's
  step; a reset event sets no when it happens; a change that is no reset event (a merge of main, a change of base) keeps
  it, or carries a pre-upgrade approval at the merge (`carriesLegacy`). The forward-merge comparison and its read are
  gone, and with them the read's guarantees. The step-level statements are `ApprovalBool.lean`'s.
- G3 `SettleTellsOnce` (`settleRound_tells_once`): a stuck round is told once for each head and cause.
- G4 `ResetOwesRerun`, `RoundNamesNoLimit` (`resetApproval_owes_rerun`, `settleRound_round_names_no_limit`): no wait
  forever at an approval that reads no; the round's own obligation (since c2101c3a the generic Open of kind `round`)
  keeps the start limit (the owner's ask d5dc55fd).
- G5 `SettleKeepsMergedWork` (`settleRound_keeps_merged_work`, with N4's exact equation `settleRound_onMain`): work
  merged to main is never sent back by the round.

The module imports only the copy and the proof modules that build with it (`PullRequestRules`, `RoundRules`,
`Rows/*`). G5 reads every function a passing step calls through `frame_step` (the pattern of `C5Settle.lean`'s
`adds_step`), and a step's count of returns through `Rows.Frame`'s `enter_frame`.
-/

namespace Workflow.Round

open Workflow Workflow.Rows

set_option linter.unusedSimpArgs false

/-! ## G1: one decision per round -/

/-- The event `e` with its review a comment, which decides nothing (R27, "Who decides": "a COMMENT decides nothing"). -/
def commentOf (e : Event) : Event :=
  { e with pullRequest := { e.pullRequest with review := { e.pullRequest.review with state := "commented" } } }

/-- INFRA-3570 spec v109, R27, "A review of an earlier run": "A review given for an earlier run of the step decides
nothing. For Legion's own review, the run is the entry that its submission names. For a person's review, it is the time
of the review against the start of the run, with 10 seconds for the two clocks." `e` is a deciding review of the review
step of the task it names, for an entry other than the entry of the step's run (Legion's own, not consumed while the
step waits for its agent), or submitted more than ten seconds before that run's entry was raised (a person's, with a
submission time). A person's review with no submission time (`submitted` 0) has no time to read against the run's
start and is of this run, as the engine's `earlierRound` counts it (`review.SubmittedAt.IsZero()` answers not
earlier). -/
def EarlierRunReview (s : State) (e : Event) : Prop :=
  e.kind = EventPullRequest ∧ e.pullRequest.cause = CauseReview ∧
  (e.pullRequest.review.state = DecisionApproved ∨ e.pullRequest.review.state = DecisionChangesRequested) ∧
  let t := s.tasks.getD (taskIndex s.tasks e.pullRequest.task).1 default
  let run := entryRun s.runs t.id (rolePlace t Reviewer) Reviewer
  (e.pullRequest.review.byApp = true ∧ t.wait ≠ WaitAgent ∧ e.pullRequest.review.entry ≠ 0 ∧ run.2 = true ∧
      e.pullRequest.review.entry ≠ run.1.entry ∨
    e.pullRequest.review.byApp = false ∧ e.pullRequest.review.submitted ≠ 0 ∧ run.1.raisedAt ≠ 0 ∧
      e.pullRequest.review.submitted + answerSkew < run.1.raisedAt)

/-- G1 over a step function: a review of an earlier run does what a comment does, over the whole step. -/
def StepEarlierRunDecidesNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ s e, EarlierRunReview s e → stepFn s e = stepFn s (commentOf e)

/-- A review of the run `run` (`ran` whether one stands) of the review step of `t` is of an earlier run. -/
def Earlier (t : Task) (run : Run × Bool) (rv : Review) : Prop :=
  rv.byApp = true ∧ t.wait ≠ WaitAgent ∧ rv.entry ≠ 0 ∧ run.2 = true ∧ rv.entry ≠ run.1.entry ∨
    rv.byApp = false ∧ rv.submitted ≠ 0 ∧ run.1.raisedAt ≠ 0 ∧ rv.submitted + answerSkew < run.1.raisedAt

theorem reviewOn_comment (st : Stepping) (ti : Nat) (rv : Review) :
    reviewOn st ti { rv with state := "commented" } = st := by
  unfold reviewOn
  simp [DecisionApproved, DecisionChangesRequested]

theorem reviewOn_earlier (st : Stepping) (ti : Nat) (rv : Review)
    (hs : rv.state = DecisionApproved ∨ rv.state = DecisionChangesRequested)
    (hE : Earlier (st.s.tasks.getD ti default)
      (entryRun st.s.runs (st.s.tasks.getD ti default).id (rolePlace (st.s.tasks.getD ti default) Reviewer) Reviewer)
      rv) :
    reviewOn st ti rv = st := by
  generalize ht : st.s.tasks.getD ti default = t at hE
  generalize hr : entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer = run at hE
  obtain ⟨run, ran⟩ := run
  simp only [Earlier] at hE
  have hd : (rv.state == "dismissed") = false := by rcases hs with h | h <;> rw [h] <;> decide
  have hs' : (rv.state != DecisionApproved && rv.state != DecisionChangesRequested) = false := by
    rcases hs with h | h <;> rw [h] <;> decide
  unfold reviewOn
  simp only [Id.run]
  rw [ht]
  rcases hE with ⟨hb, hw, he0, hran, hne⟩ | ⟨hb, hsub, hra, hlt⟩
  · have h1 : (rv.byApp && t.wait == WaitAgent) = false := by simp [hb, hw]
    have h2 : (rv.byApp && rv.entry != 0 && ran && rv.entry != run.entry) = true := by
      simp [hb, he0, hran, hne]
    simp only [hd, hs', hr, h1, h2, Bool.false_eq_true, ↓reduceIte, ite_self]
    rfl
  · have h3 : (rv.submitted != 0 && run.raisedAt != 0 && decide (rv.submitted + answerSkew < run.raisedAt)) = true := by
      simp [hsub, hra, hlt]
    simp only [hd, hs', hr, hb, h3, Bool.false_and, Bool.not_false, Bool.true_and, Bool.false_eq_true, ↓reduceIte,
      ite_self]
    rfl

theorem roundEvent_earlier (s : State) (at_ : Core.Time) (p : PullRequestEvent) (hc : p.cause = CauseReview)
    (hs : p.review.state = DecisionApproved ∨ p.review.state = DecisionChangesRequested)
    (hE : Earlier (s.tasks.getD (taskIndex s.tasks p.task).1 default)
      (entryRun s.runs (s.tasks.getD (taskIndex s.tasks p.task).1 default).id
        (rolePlace (s.tasks.getD (taskIndex s.tasks p.task).1 default) Reviewer) Reviewer) p.review) :
    roundEvent s at_ p = roundEvent s at_ { p with review := { p.review with state := "commented" } } := by
  have hrv := reviewOn_earlier { s := s, effects := [], «at» := at_ } (taskIndex s.tasks p.task).1 p.review hs hE
  generalize hti : taskIndex s.tasks p.task = q at hrv
  obtain ⟨ti, found⟩ := q
  dsimp only at hrv
  unfold roundEvent
  cases found
  · simp only [hti, Bool.not_false, ↓reduceIte]
  · simp only [hti, hc, hrv, reviewOn_comment, roundOnly_review, Bool.not_true, Bool.false_eq_true, ↓reduceIte,
      bne_self_eq_false, Bool.and_false, Bool.false_and, beq_self_eq_true]

/-- G1: a review given for an earlier run of the review step decides nothing (INFRA-3570 spec v109, R27, "A review of
an earlier run"). -/
theorem step_earlier_run_decides_nothing : StepEarlierRunDecidesNothing step := by
  intro s e h
  obtain ⟨hk, hc, hs, hE⟩ := h
  have hc' : e.pullRequest.cause ≠ "" := by rw [hc]; decide
  rw [pull_request_round_event s e hk hc', pull_request_round_event s (commentOf e) hk hc']
  exact roundEvent_earlier s e.«at» e.pullRequest hc hs hE

/-! ## G2: the approval is yes or no (INFRA-3570 spec v117, R13 and design rows 12 and 13) -/

/-- R13 v117 ("the merger reads it when it merges a head") and point 4 of 2026-12-17 23:31Z (the merger merges once no
stale step runs again): the approval of the task's own pull request reads yes, or the task's line has no reviewer's
step, and no step of the task at `ti` whose pass went stale runs again. Restated for S3's Go c2101c3a (old form:
`st.s.pullRequest.approval.yes = true ∧ (st.s.tasks.getD ti default).reruns = []`): a line with no reviewer's step
merges on no (`merges := len(t.Reruns) == 0 && (!needsReview || pr.Approval.Yes)`, Go `core/workflow/approval.go:150`
and `:156`; `Faults/RoundMergeUnapproved.merge_may_old_false`). -/
def MergeMay (st : Stepping) (ti : Nat) : Prop :=
  (st.s.pullRequest.approval.yes = true ∨ rolePlace (st.s.tasks.getD ti default) Reviewer = 0) ∧
    (st.s.tasks.getD ti default).reruns = []

/-- G2 (1) over a teller of the merger: a merger newly told to merge at the head is told so only where the approval
reads yes there, or the task's line has no reviewer's step (`MergeMay`). Restated from S3's
`MergeToldOnlyWhereApproved`, and for c2101c3a through `MergeMay`. -/
def MergeOnlyOnYes (tell : Stepping → Nat → Stepping) : Prop :=
  ∀ st ti, (tell st ti).s.pullRequest.mergerTold = "merge@" ++ st.s.pullRequest.head →
    st.s.pullRequest.mergerTold ≠ "merge@" ++ st.s.pullRequest.head → MergeMay st ti

/-- G2 (2) over a change of the task's own pull request (`State.ownsPullRequest`): a change that is a reset event
(`resetBy`: a head change without a forward merge of main, other than a return to the exact approved head, R13 v117
with the owner's answer to D7 and c2101c3a) leaves the approval reading no. Restated over `changeOn`'s event from S3's
change from `old`, whose reset events (a change of base, a head back at the head Legion read up to) the owner's answer
replaced. -/
def ChangeResetReadsNo (chg : Stepping → Nat → PullRequestEvent → Stepping) : Prop :=
  ∀ st ti p, State.ownsPullRequest st.s p.pullRequest = true →
    (resetBy (.change st.s.pullRequest p.pullRequest p.newWork)).isSome = true →
    (chg st ti p).s.pullRequest.approval.yes = false

/-- Go's `carryLegacyApproval` test (`core/workflow/approval.go:531-545` at c2101c3a) at a move of the task's own pull
request to `p.pullRequest` from `st`'s: the task at `ti` stands at its merge on a line with a reviewer's step, the pull
request the event carries is open, no approval reads yes, none was ever reset (`resetWhy` empty), no rerun is owed, and
the reviewer's row recorded an approval of exactly the head the move starts from. -/
def carriesLegacy (st : Stepping) (ti : Nat) (p : PullRequestEvent) : Bool :=
  let t := st.s.tasks.getD ti default
  let place := rolePlace t Reviewer
  let d := (rowAt st.s.rows t.id place Reviewer).decision
  !(place == 0 || standing t != Merging || p.pullRequest.state != PullRequestOpen || st.s.pullRequest.approval.yes ||
      st.s.pullRequest.resetWhy != "" || !t.reruns.isEmpty) &&
    (st.s.pullRequest.head != "" && d.state == DecisionApproved && d.head == st.s.pullRequest.head)

/-- G2 (3) over a change of the task's own pull request: a change that is no reset event (a merge of main, extra edits
included; a change of base; R13 v117 with the owner's answer to D7) leaves the approval as it was, or, since S3's Go
c2101c3a, a forward move at the merge with no new work carries a pre-upgrade approval to yes at the head the move
starts from (`carriesLegacy`; Go `carryLegacyApproval`, `core/workflow/approval.go:531-550`, called at `:512-514`).
Restated for c2101c3a (old form: the approval as it was, with no exception;
`Faults/RoundMergeUnapproved.change_keeps_old_false`). -/
def ChangeKeeps (chg : Stepping → Nat → PullRequestEvent → Stepping) : Prop :=
  ∀ st ti p, State.ownsPullRequest st.s p.pullRequest = true →
    resetBy (.change st.s.pullRequest p.pullRequest p.newWork) = none →
    (chg st ti p).s.pullRequest.approval = st.s.pullRequest.approval ∨
      p.newWork = false ∧ p.pullRequest.head ≠ st.s.pullRequest.head ∧ carriesLegacy st ti p = true ∧
        (chg st ti p).s.pullRequest.approval = { yes := true, head := st.s.pullRequest.head }

theorem hold_ne_merge (x y : String) : "hold" ++ "@" ++ x ≠ "merge@" ++ y := by
  intro h
  have := congrArg (fun s => s.toList.head?) h
  simp at this

/-- The mark `tellMerger` leaves: the mark as it was, or the mark of the head it tells, `merge` where no stale step runs
again and, on a line with a reviewer's step, the approval reads yes; else `hold`. Restated for S3's Go c2101c3a (old
form: `merge` exactly where `(approval.yes && reruns.isEmpty) = true`): a line with no reviewer's step merges on no
(Go `core/workflow/approval.go:150` and `:156`; `Faults/RoundMergeUnapproved.tellMerger_told_old_false`). -/
theorem tellMerger_told (st : Stepping) (ti : Nat) :
    (tellMerger st ti).s.pullRequest.mergerTold = st.s.pullRequest.mergerTold ∨
    (tellMerger st ti).s.pullRequest.mergerTold =
      (if ((st.s.tasks.getD ti default).reruns.isEmpty &&
          (!(rolePlace (st.s.tasks.getD ti default) Reviewer != 0) || st.s.pullRequest.approval.yes)) = true
        then "merge" else "hold") ++ "@" ++ st.s.pullRequest.head := by
  unfold tellMerger
  simp only [Id.run]
  repeat' split
  all_goals first
    | exact Or.inl rfl
    | exact Or.inr rfl

/-- G2 (1) (INFRA-3570 spec v117, R13: "the merger reads it when it merges a head"; c2101c3a): the merger is told to
merge a head only where the approval reads yes, or the task's line has no reviewer's step, and no stale step runs
again. -/
theorem tellMerger_merges_only_on_yes : MergeOnlyOnYes tellMerger := by
  intro st ti h1 h2
  rcases tellMerger_told st ti with h | h
  · exact absurd (h.symm.trans h1) h2
  · rw [h] at h1
    split at h1
    · rename_i hm
      have hrr : (st.s.tasks.getD ti default).reruns = [] := by
        cases h' : (st.s.tasks.getD ti default).reruns
        · rfl
        · rw [h'] at hm
          simp at hm
      refine ⟨?_, hrr⟩
      cases hy : st.s.pullRequest.approval.yes
      · right
        rw [hy] at hm
        cases hb : (rolePlace (st.s.tasks.getD ti default) Reviewer != 0)
        · simpa using hb
        · rw [hb] at hm
          simp at hm
      · exact Or.inl rfl
    · exact absurd h1 (hold_ne_merge _ _)

/-! ### What keeps the pull request -/

theorem mootOwed_pr (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.pullRequest = st.s.pullRequest := by
  unfold mootOwed
  simp only [Id.run_bind]
  split
  all_goals
    exact forIn_inv (β := Stepping × List Owed) _ _ _ (fun p => p.1.s.pullRequest = st.s.pullRequest) rfl
      (fun o p hp => by split <;> exact hp)

theorem withdrawAgentWaits_pr (st : Stepping) (which : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    (withdrawAgentWaits st which by_).s.pullRequest = st.s.pullRequest := by
  unfold withdrawAgentWaits
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun p => p.1.s.pullRequest = st.s.pullRequest) rfl ?_
  intro _ p hp
  split
  · exact hp
  · split
    · exact hp
    · exact hp

theorem mootAgentTask_pr (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.pullRequest = st.s.pullRequest :=
  withdrawAgentWaits_pr st _ by_

theorem supersedeReruns_pr (st : Stepping) (t : Task) : (supersedeReruns st t).s.pullRequest = st.s.pullRequest := by
  unfold supersedeReruns
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  show (withdrawAgentWaits _ _ _).s.pullRequest = _
  rw [withdrawAgentWaits_pr]
  refine forIn_inv (β := Stepping) _ _ _ (fun p => p.s.pullRequest = st.s.pullRequest) rfl ?_
  intro _ p hp
  repeat' split
  all_goals first | exact (mootOwed_pr _ _ _).trans hp | exact hp

theorem tellEnded_pr (st : Stepping) (n : Notice) : (tellEnded st n).s.pullRequest = st.s.pullRequest := by
  unfold tellEnded
  split <;> rfl

theorem rememberRunningAgent_pr (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent st t step claim).s.pullRequest = st.s.pullRequest := by
  unfold rememberRunningAgent
  split <;> rfl

theorem waitAgent_pr (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    (waitAgent st t step start since).s.pullRequest = st.s.pullRequest := by
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  exact mootAgentTask_pr _ _ _

theorem takeMerge_pr (st : Stepping) (t : Task) (step : LineStep) (claim : String) (n : Notice) :
    (takeMerge st t step claim n).s.pullRequest = st.s.pullRequest := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  exact tellEnded_pr _ _

theorem ite_s_pr {c : Prop} [Decidable c] (a b : Stepping) :
    (if c then a else b).s.pullRequest = if c then a.s.pullRequest else b.s.pullRequest := by
  split <;> rfl

theorem ite_id_s_pr {c : Prop} [Decidable c] (a b : Id Stepping) :
    (Stepping.s (@ite (Id Stepping) c _ a b)).pullRequest =
      if c then (Stepping.s a).pullRequest else (Stepping.s b).pullRequest := by
  split <;> rfl

theorem emit_pr (st : Stepping) (e : Effect) : (emit st e).2.s.pullRequest = st.s.pullRequest := rfl

theorem owe_pr (st : Stepping) (k : EffectKind) (o : Owe) : (owe st k o).s.pullRequest = st.s.pullRequest := rfl

theorem enterReady_pr (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (fromAgent : Bool) (failed : FailedInput) :
    (enterReady st t step claim mb c reason n fromAgent failed).s.pullRequest = st.s.pullRequest := by
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, ite_s_pr, ite_id_s_pr, ite_self, emit_pr,
    tellEnded_pr, owe_pr, rememberRunningAgent_pr, mootOwed_pr, mootAgentTask_pr, takeMerge_pr]

theorem holdRerun_pr (st : Stepping) (view : Task) (step : LineStep) (claim reason : String) :
    (holdRerun st view step claim reason).s.pullRequest = st.s.pullRequest := by
  unfold holdRerun
  simp only [waitAgent_pr, mootOwed_pr]
  split <;> rfl

theorem rerunStart_pr (st : Stepping) (view : Task) (step : LineStep) (claim reason : String) :
    (rerunStart st view step claim reason).s.pullRequest = st.s.pullRequest := by
  unfold rerunStart
  split
  · exact holdRerun_pr _ _ _ _ _
  · exact enterReady_pr _ _ _ _ _ _ _ _ _ _

theorem oweRerun_pr (st : Stepping) (ti : Nat) :
    (oweRerun st ti).s.pullRequest = st.s.pullRequest := by
  unfold oweRerun
  dsimp only
  split
  · rfl
  · split
    · exact (rerunStart_pr _ _ _ _ _).trans (Rows.forgetRunningAgent_pullRequest _ _)
    · rfl

theorem tellMerger_approval (st : Stepping) (ti : Nat) :
    (tellMerger st ti).s.pullRequest.approval = st.s.pullRequest.approval := by
  unfold tellMerger
  simp only [Id.run]
  repeat' split
  all_goals rfl

/-- A reset's rerun leaves the approval as it read: it binds the merge's pull request, writes the reruns and the
starts, and tells the merger. -/
theorem rerunAgain_approval (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) :
    (rerunAgain st ti why stale newCommit).s.pullRequest.approval = st.s.pullRequest.approval := by
  have hbind : ∀ X : Stepping, (bindMergePull X ti).s.pullRequest = X.s.pullRequest := by
    intro X
    unfold bindMergePull
    dsimp only
    split <;> rfl
  have hruns : ∀ X : Stepping, (bindReruns X ti why stale newCommit).s.pullRequest = X.s.pullRequest := by
    intro X
    unfold bindReruns
    dsimp only
    split
    · rw [oweRerun_pr]
      exact supersedeReruns_pr _ _
    · exact supersedeReruns_pr _ _
  unfold rerunAgain
  rw [tellMerger_approval, hruns, hbind]

/-- A reset leaves the approval reading no: it sets no where the approval reads yes, and leaves one that reads no. -/
theorem resetApproval_reads_no (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) :
    (resetApproval st ti why stale newCommit).s.pullRequest.approval.yes = false := by
  unfold resetApproval
  split
  · rename_i hg
    simpa using hg
  · dsimp only
    split
    · rw [rerunAgain_approval]
    · rfl

/-- An event of the task's own pull request that `resetBy` names leaves the approval reading no. -/
theorem resetOn_reads_no (st : Stepping) (ti : Nat) (o : OwnEvent) (h : (resetBy o).isSome = true) :
    (resetOn st ti o).s.pullRequest.approval.yes = false := by
  unfold resetOn
  split
  · dsimp only
    split
    · exact resetApproval_reads_no _ _ _ _ _
    · rename_i hy
      split
      · rw [rerunAgain_approval]
        split <;> simpa using hy
      · simpa using hy
  · simp_all

/-- An event that `resetBy` does not name changes nothing through `resetOn`. -/
theorem resetOn_none (st : Stepping) (ti : Nat) (o : OwnEvent) (h : resetBy o = none) : resetOn st ti o = st := by
  unfold resetOn
  rw [h]

/-- `resetBy` reads of a change of the pull request only its heads and whether it carries new work. -/
theorem resetBy_change_head (old new new' : PullRequest) (w : Bool) (h : new'.head = new.head) :
    resetBy (.change old new' w) = resetBy (.change old new w) := by
  simp only [resetBy, h]

/-- The task's own pull request as `changeOn` takes it: the event's, with the fields the core alone writes kept. -/
def ownTaken (st : Stepping) (p : PullRequestEvent) : Stepping :=
  let pr : PullRequest := { p.pullRequest with approval := st.s.pullRequest.approval,
                                                resetWhy := st.s.pullRequest.resetWhy,
                                                mergerTold := st.s.pullRequest.mergerTold,
                                                seenAt := st.s.pullRequest.seenAt, seenId := st.s.pullRequest.seenId }
  { st with s.pullRequest := pr }

/-- `changeOn` on the task's own pull request: the event's pull request with the fields the core alone writes kept
(`ownTaken`), its approval reset where the change carries new work (`resetOn`), else, where the head moves, a
pre-upgrade approval carried or the reviewer's step owed again (`carryLegacyApproval`), and the merger told what it
reads (`tellMerger`). Restated for S3's Go c2101c3a (old form: `tellMerger (resetOn (ownTaken st p) ti (.change
st.s.pullRequest (ownTaken st p).s.pullRequest p.newWork)) ti`): a forward move at the merge carries
(`core/workflow/approval.go:510-519`; `Faults/RoundMergeUnapproved.changeOn_own_old_false`). -/
theorem changeOn_own (st : Stepping) (ti : Nat) (p : PullRequestEvent)
    (ho : State.ownsPullRequest st.s p.pullRequest = true) :
    changeOn st ti p =
      tellMerger
        (if p.newWork = true then resetOn (ownTaken st p) ti (.change st.s.pullRequest (ownTaken st p).s.pullRequest true)
         else if (st.s.pullRequest.head != p.pullRequest.head) = true then
           carryLegacyApproval (ownTaken st p) ti st.s.pullRequest.head
         else ownTaken st p) ti := by
  unfold changeOn
  simp only [ho, ↓reduceIte]
  rfl

/-- A change with no new work is no reset event. -/
theorem resetBy_change_noWork (old new : PullRequest) : resetBy (.change old new false) = none := rfl

/-- G2 (2) (INFRA-3570 spec v117, R13: "An event that resets the approval sets it to no when the event happens"; the
owner's answer to D7): a change of the task's own pull request that is a reset event, a head change without a forward
merge of main, leaves the approval reading no. Restated from S3's `approvalOnChange_reset_reads_no` over `changeOn`,
whose reset events the owner's answer gives: equal to the rule. -/
theorem changeOn_reset_reads_no : ChangeResetReadsNo changeOn := by
  intro st ti p ho hs
  have hw : p.newWork = true := by
    cases hw : p.newWork
    · rw [hw, resetBy_change_noWork] at hs
      cases hs
    · rfl
  have hs' := hs
  rw [hw] at hs'
  rw [changeOn_own st ti p ho, tellMerger_approval, if_pos hw]
  exact resetOn_reads_no _ _ _
    (by rw [resetBy_change_head st.s.pullRequest p.pullRequest (ownTaken st p).s.pullRequest true rfl]; exact hs')

/-- `carryLegacyApproval` at `changeOn`'s forward move: the approval as it was, or, where `carriesLegacy` holds, yes at
the head the move starts from. -/
theorem carry_approval (st : Stepping) (ti : Nat) (p : PullRequestEvent) :
    (carryLegacyApproval (ownTaken st p) ti st.s.pullRequest.head).s.pullRequest.approval = st.s.pullRequest.approval ∨
      carriesLegacy st ti p = true ∧
        (carryLegacyApproval (ownTaken st p) ti st.s.pullRequest.head).s.pullRequest.approval =
          { yes := true, head := st.s.pullRequest.head } := by
  unfold carryLegacyApproval ownTaken
  dsimp only
  split
  · exact Or.inl rfl
  · next hg =>
    simp only [Bool.not_eq_true] at hg
    split
    · next hd =>
      right
      refine ⟨?_, ?_⟩
      · unfold carriesLegacy
        dsimp only
        rw [hg, hd]
        rfl
      · simp only [Bool.and_eq_true, beq_iff_eq] at hd
        exact congrArg (fun h => ({ yes := true, head := h } : Approval)) hd.2
    · exact Or.inl (rerunAgain_approval _ _ _ _ _)

/-- G2 (3) (INFRA-3570 spec v117, R13, with the owner's answer to D7: a merge of main never resets, extra edits
included, and a change of base resets nothing; c2101c3a's legacy carry): a change of the task's own pull request that
is no reset event leaves the approval as it was, or carries a pre-upgrade approval; `tellMerger` writes only the
merger's mark. Restated from S3's `approvalOnChange_no_reset_keeps` over `changeOn`, and for c2101c3a through
`ChangeKeeps`. -/
theorem changeOn_no_reset_keeps : ChangeKeeps changeOn := by
  intro st ti p ho hn
  rw [changeOn_own st ti p ho, tellMerger_approval]
  by_cases hw : p.newWork = true
  · rw [if_pos hw]
    have hn' := hn
    rw [hw] at hn'
    have hn'' : resetBy (.change st.s.pullRequest (ownTaken st p).s.pullRequest true) = none := by
      rw [resetBy_change_head st.s.pullRequest p.pullRequest (ownTaken st p).s.pullRequest true rfl]
      exact hn'
    left
    rw [resetOn_none _ _ _ hn'']
    try rfl
  · rw [if_neg hw]
    have hw' : p.newWork = false := by simpa using hw
    by_cases hh : (st.s.pullRequest.head != p.pullRequest.head) = true
    · rw [if_pos hh]
      rcases carry_approval st ti p with h | ⟨hc, h⟩
      · exact Or.inl h
      · exact Or.inr ⟨hw', fun e => bne_iff_ne.mp hh e.symm, hc, h⟩
    · rw [if_neg hh]
      exact Or.inl rfl

/-! ## G3: a stuck round is told once -/

/-- INFRA-3570 spec v109, R27, "A stuck round": "Legion tells the owner once for each head and cause. The agent's own
review given after its report tells the owner each time it leaves the round stuck"; N2. A settle of a round stuck on a
cause other than the merge state (whose findings `tellStuckMergeState` tells once, the core's rule before S3), already
told for its head and cause on the review step's row and on the decision it is stuck on, adds no notice, unless the
reviewer's own answer (`byAnswer`) caused it. The settle may add the round effect of LEGION's site ii (`openRound`),
which is no notice. -/
def SettleTellsOnce (settle : Stepping → Nat → Row → String → Core.Time → Handoff → Notice → StepRecord → Stepping) :
    Prop :=
  ∀ st ti row by_ «at» c n w,
    let r := reviewRound st.s (st.s.tasks.getD ti default) row «at»
    r.outcome = .roundStuck → r.cause ≠ .stuckMergeState → by_ ≠ byAnswer →
    row.decision.stuck.contains (stuckWord r) = true →
    (if r.other > 0 then (st.s.linked.getD (r.other - 1) default).decision.stuck
     else (rowAt st.s.rows row.task row.place row.role).decision.stuck).contains (stuckWord r) = true →
    ∀ f ∈ (settle st ti row by_ «at» c n w).effects.drop st.effects.length, f.kind ≠ EffectNotice

/-- `put` writes `v` after the first `i` elements of `l`, for some `i`: in place of the element at `i`, or before it. -/
theorem put_shape {α : Type} [Inhabited α] (l : List α) (v : α) (cmp : α → α → Ordering) :
    ∃ i rest, put l v cmp = l.take i ++ v :: rest := by
  unfold put
  have hb : (binarySearchFunc l v cmp).2 = true → (binarySearchFunc l v cmp).1 < l.length := by
    unfold binarySearchFunc
    dsimp only [Id.run, bind, pure]
    intro h
    simp only [Bool.and_eq_true, decide_eq_true_eq] at h
    exact h.1
  generalize binarySearchFunc l v cmp = r at hb
  obtain ⟨i, found⟩ := r
  cases found
  · exact ⟨i, l.drop i, by simp⟩
  · exact ⟨i, l.drop (i + 1), by simp [List.set_eq_take_append_cons_drop, hb rfl]⟩

/-- The first element `p` takes of `l` with `v` written after its first `i` elements, `p v`: `v`, where none of those
`i` takes, else the first of `l`. -/
theorem find_shape {α : Type} (p : α → Bool) (l : List α) (i : Nat) (v : α) (rest : List α) (hv : p v = true) :
    (l.take i ++ v :: rest).find? p = some v ∨ (l.take i ++ v :: rest).find? p = l.find? p := by
  have hl : l.find? p = (l.take i ++ l.drop i).find? p := by rw [List.take_append_drop]
  rw [hl, List.find?_append, List.find?_append]
  cases h : (l.take i).find? p <;> simp [List.find?_cons, hv]

/-- The row `rowAt` reads at the key of a row `putRow` wrote: that row, or the one it read before. -/
theorem rowAt_putRow (rows : List Row) (w : Row) :
    rowAt (putRow rows w) w.task w.place w.role = w ∨
      rowAt (putRow rows w) w.task w.place w.role = rowAt rows w.task w.place w.role := by
  obtain ⟨i, rest, h⟩ := put_shape rows w (fun x y =>
    (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role))
  have hput : putRow rows w = rows.take i ++ w :: rest := h
  rw [PullRequestRules.rowAt_eq, PullRequestRules.rowAt_eq, hput]
  rcases find_shape (fun x : Row => x.task == w.task && x.place == w.place && x.role == w.role) rows i w rest
    (by simp) with h1 | h1
  · left
    rw [h1]
  · right
    rw [h1]

theorem withoutDeferred_key (row : Row) :
    (withoutDeferred row).task = row.task ∧ (withoutDeferred row).place = row.place ∧
      (withoutDeferred row).role = row.role := by
  unfold withoutDeferred
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  split <;> exact ⟨rfl, rfl, rfl⟩

theorem withoutDeferred_stuck (row : Row) : (withoutDeferred row).decision.stuck = row.decision.stuck := by
  unfold withoutDeferred
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  split <;> rfl

/-- A round stuck other than on the merge state, already told for its head and cause on the decision it is stuck on
and on the review step's row, adds no effect, where the reviewer's own answer did not cause it. -/
theorem stuckRound_effects (st : Stepping) (t : Task) (row : Row) (r : Round) (by_ : String) (hby : by_ ≠ byAnswer)
    (hrow : row.decision.stuck.contains (stuckWord r) = true)
    (hd : (if r.other > 0 then (st.s.linked.getD (r.other - 1) default).decision.stuck
       else (rowAt st.s.rows row.task row.place row.role).decision.stuck).contains (stuckWord r) = true) :
    (stuckRound st t row r by_).effects = st.effects := by
  have hans : (by_ == byAnswer) = false := by simpa using hby
  by_cases hpos : r.other > 0
  · simp only [hpos, ↓reduceIte] at hd
    unfold stuckRound
    simp only [Id.run, hans, hpos, hd, Bool.not_false, Bool.true_and, Bool.and_true, ↓reduceIte, Bool.false_eq_true]
    repeat' split
    all_goals rfl
  · simp only [hpos, ↓reduceIte] at hd
    have hput : (rowAt (putRow st.s.rows (withoutDeferred row)) row.task row.place row.role).decision.stuck.contains
        (stuckWord r) = true := by
      obtain ⟨h1, h2, h3⟩ := withoutDeferred_key row
      have h := rowAt_putRow st.s.rows (withoutDeferred row)
      rw [h1, h2, h3] at h
      rcases h with h | h
      · rw [h, withoutDeferred_stuck]
        exact hrow
      · rw [h]
        exact hd
    unfold stuckRound
    simp only [Id.run, hans, hpos, hd, hput, Bool.not_false, Bool.true_and, Bool.and_true, ↓reduceIte,
      Bool.false_eq_true]
    repeat' split
    all_goals rfl

/-- `settleRound` on a round stuck other than on the merge state (since c2101c3a through `tellStuck`). -/
theorem settleRound_stuck (st : Stepping) (ti : Nat) (row : Row) (by_ : String) (at_ : Core.Time) (c : Handoff)
    (n : Notice) (w : StepRecord)
    (ho : (reviewRound st.s (st.s.tasks.getD ti default) row at_).outcome = .roundStuck)
    (hc : (reviewRound st.s (st.s.tasks.getD ti default) row at_).cause ≠ .stuckMergeState) :
    settleRound st ti row by_ at_ c n w =
      roundOpens (stuckRound st (st.s.tasks.getD ti default) row
        (reviewRound st.s (st.s.tasks.getD ti default) row at_) by_) ti by_ := by
  have e1 : (RoundOutcome.roundStuck == RoundOutcome.roundRejected) = false := by decide
  have e2 : (RoundOutcome.roundStuck == RoundOutcome.roundApproved) = false := by decide
  have e3 : (RoundOutcome.roundStuck == RoundOutcome.roundStuck) = true := by decide
  have hc' : ((reviewRound st.s (st.s.tasks.getD ti default) row at_).cause == .stuckMergeState) = false := by
    simpa using hc
  unfold settleRound tellStuck
  simp only [Id.run, ho, e1, e2, e3, hc', Bool.false_eq_true, ↓reduceIte]
  rfl

/-- What `openRound` emits (INFRA-6532 spec R7, revised 2026-12-19; Go `openRound`, `core/workflow/review.go:540-550`
at c2101c3a): the round's Open (`roundEffect`), where the task is due a round, its round stands and does not wait on
GitHub; else nothing. -/
theorem openRound_effects (st : Stepping) (ti : Nat) :
    (openRound st ti).effects =
      if (roundDue st ti && roundStands (st.s.tasks.getD ti default) &&
          !roundWaits st.s (st.s.tasks.getD ti default)) = true then
        st.effects ++ [{ roundEffect st.s (st.s.tasks.getD ti default) with id := st.s.lastEffect + 1 }]
      else st.effects := by
  unfold openRound
  dsimp only
  by_cases h : (roundDue st ti && roundStands (st.s.tasks.getD ti default) &&
      !roundWaits st.s (st.s.tasks.getD ti default)) = true
  · simp only [h, ↓reduceIte]
    rfl
  · simp only [h, Bool.false_eq_true, ↓reduceIte]

/-- What `roundOpens` adds is the round's own Open, or nothing. Restated for S3's Go c2101c3a (old form:
`f.kind = EffectRound`): the round effect is gone, and the round's obligation is the generic `EffectOpen` of kind
`round` (`roundEffect`, `core/workflow/review.go:546-548`). -/
theorem roundOpens_new (st : Stepping) (ti : Nat) (by_ : String) :
    ∀ f ∈ (roundOpens st ti by_).effects.drop st.effects.length,
      f.kind = EffectOpen ∧ f.«open».kind = ObligationRound := by
  intro f hf
  unfold roundOpens at hf
  split at hf
  · rw [openRound_effects] at hf
    split at hf
    · simp only [List.drop_left, List.mem_singleton] at hf
      rw [hf]
      exact ⟨rfl, rfl⟩
    · simp at hf
  · simp at hf

/-- G3 (INFRA-3570 spec v109, R27, "A stuck round": "Legion tells the owner once for each head and cause"; N2): a
round stuck on any cause but the merge state, already told for its head and cause, tells the owner nothing more,
unless the reviewer's own answer caused it. -/
theorem settleRound_tells_once : SettleTellsOnce settleRound := by
  intro st ti row by_ at_ c n w
  dsimp only
  intro ho hc hby hrow hd f hf
  rw [settleRound_stuck st ti row by_ at_ c n w ho hc] at hf
  have he := stuckRound_effects st (st.s.tasks.getD ti default) row
    (reviewRound st.s (st.s.tasks.getD ti default) row at_) by_ hby hrow hd
  have hk := roundOpens_new _ ti by_ f (by rw [he]; exact hf)
  rw [hk.1]
  decide

/-! ## G4: no wait forever at an approval that reads no, nor on GitHub -/

/-- INFRA-6532 R7 ("Every wait has a time limit"); LEGION 2026-12-17 23:31Z ("S3 keeps G4 (no wait forever at an ended
approval)"), points 1-3; R13 ("That step runs again at the new head while the task stays at its merge"). The approval
of a task that stands at its merge with no stale step running resets: its first stale step at a place that is no
merge is owed (`owe_task`) or held for its busy agent (`await_agent`) at that place, so the task does not wait at its
did not end" is spec v117's "the approval reads yes", equal strength. Restated for Go 4d334b0d's `newCommit` (the
reset's fifth argument): the owe holds whether or not the reset came with a new commit. -/
def ResetOwesRerun (reset : Stepping → Nat → String → List Int64 → Bool → Stepping) : Prop :=
  ∀ st ti why stale newCommit p,
    let t := st.s.tasks.getD ti default
    ti < st.s.tasks.length → standing t = Merging → t.reruns = [] → st.s.pullRequest.approval.yes = true →
    (joinReruns t stale).head? = some p → (stepAt t p).2 = true → (stepAt t p).1.phase ≠ Merging →
    ∃ f ∈ (reset st ti why stale newCommit).effects,
      (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧ f.owe.task = t.id ∧ f.owe.place = p

theorem tellMerger_grows (st : Stepping) (ti : Nat) : ∃ l, (tellMerger st ti).effects = st.effects ++ l := by
  unfold tellMerger
  simp only [Id.run]
  repeat' split
  all_goals first | exact ⟨[], (List.append_nil _).symm⟩ | exact ⟨_, rfl⟩

theorem exists_tellMerger {P : Effect → Prop} (st : Stepping) (ti : Nat) (h : ∃ f ∈ st.effects, P f) :
    ∃ f ∈ (tellMerger st ti).effects, P f := by
  obtain ⟨f, hf, hP⟩ := h
  obtain ⟨l, hl⟩ := tellMerger_grows st ti
  exact ⟨f, by rw [hl]; exact List.mem_append_left _ hf, hP⟩

theorem waitAgent_owes (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    ∃ f ∈ (waitAgent q t step start since).effects,
      (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧ f.owe.task = t.id ∧ f.owe.place = t.«at» := by
  obtain ⟨ms, aa, op, w, cmp, h1, -, h3, h4, -⟩ := EnterExact.waitAgent_shape q t step start since
  exact ⟨aa, by rw [h1]; simp, Or.inr h3, by rw [h4], by rw [h4]⟩

theorem enterReady_owes (q : Stepping) (t : Task) (step : LineStep) (claim reason : String)
    (hm : step.phase ≠ Merging) :
    ∃ f ∈ (enterReady q t step claim false default reason default false default).effects,
      (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧ f.owe.task = t.id ∧ f.owe.place = t.«at» := by
  obtain ⟨ms, ot, op, tail, h1, -, h3, h4, -⟩ :=
    EnterExact.enterReady_shape q t step claim false default reason default hm
  exact ⟨ot, by rw [h1]; simp, Or.inl h3, by rw [h4], by rw [h4]⟩

theorem rerunStart_owes (st : Stepping) (view : Task) (step : LineStep) (claim reason : String)
    (hm : step.phase ≠ Merging) :
    ∃ f ∈ (rerunStart st view step claim reason).effects,
      (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧ f.owe.task = view.id ∧ f.owe.place = view.«at» := by
  unfold rerunStart
  split
  · unfold holdRerun
    exact waitAgent_owes _ _ _ _ _
  · exact enterReady_owes _ _ _ _ _ hm

theorem oweRerun_owes (st : Stepping) (ti : Nat) (p : Int64)
    (hp : (st.s.tasks.getD ti default).reruns.head? = some p)
    (hok : (stepAt (st.s.tasks.getD ti default) p).2 = true)
    (hstand : standing (st.s.tasks.getD ti default) = Merging)
    (hm : (stepAt (st.s.tasks.getD ti default) p).1.phase ≠ Merging) :
    ∃ f ∈ (oweRerun st ti).effects,
      (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧ f.owe.task = (st.s.tasks.getD ti default).id ∧
        f.owe.place = p := by
  unfold oweRerun
  simp only [hp, hok, hstand, beq_self_eq_true, Bool.and_self, ↓reduceIte]
  exact rerunStart_owes _ { st.s.tasks.getD ti default with «at» := p } _ _ _ hm

/-- The rerun owed once a task `u`, written at `ti`, has stale steps. -/
theorem oweRerun_put (st : Stepping) (ti : Nat) (u : Task) (p : Int64)
    (hti : ti < st.s.tasks.length) (hp : u.reruns.head? = some p) (hok : (stepAt u p).2 = true)
    (hstand : standing u = Merging) (hm : (stepAt u p).1.phase ≠ Merging) :
    ∃ f ∈ (oweRerun { st with s.tasks := putTask st.s.tasks ti u } ti).effects,
      (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) ∧ f.owe.task = u.id ∧ f.owe.place = p := by
  have hu : (putTask st.s.tasks ti u).getD ti default = u := putTask_getD_same hti
  have h := oweRerun_owes { st with s.tasks := putTask st.s.tasks ti u } ti p
    (by simp only [hu, hp]) (by simp only [hu, hok]) (by simp only [hu, hstand]) (by simpa only [hu] using hm)
  simpa only [hu] using h

/-- Binding the merge's pull request writes back the task at `ti` with its merge bound, or leaves it: its id, place,
line, state and reruns stand either way. -/
theorem bindMergePull_getD (st : Stepping) (ti : Nat) (hti : ti < st.s.tasks.length) :
    (bindMergePull st ti).s.tasks.getD ti default = st.s.tasks.getD ti default ∨
      (bindMergePull st ti).s.tasks.getD ti default = boundToOwn (st.s.tasks.getD ti default) := by
  unfold bindMergePull
  dsimp only
  split
  · exact Or.inl rfl
  · exact Or.inr (putTask_getD_same hti)

theorem bindMergePull_length (st : Stepping) (ti : Nat) :
    (bindMergePull st ti).s.tasks.length = st.s.tasks.length := by
  unfold bindMergePull
  dsimp only
  split
  · rfl
  · simp [putTask]

/-- G4 (INFRA-6532 R7, "Every wait has a time limit"; R13, "That step runs again at the new head while the task stays
at its merge"; LEGION 2026-12-17 23:31Z, points 1-3): an approval that resets while its task waits at its merge with
no stale step running owes the first stale step's start, or holds it for its busy agent, at that step's own place. -/
theorem resetApproval_owes_rerun : ResetOwesRerun resetApproval := by
  intro st ti why stale newCommit p
  dsimp only
  intro hti hstand hre hyes hp hok hm
  rw [Rows.resetApproval_merging hyes hstand]
  unfold rerunAgain bindReruns
  apply exists_tellMerger
  generalize hY : bindMergePull { st with s.pullRequest.approval := { yes := false, head := "" },
      s.pullRequest.resetWhy := why } ti = Y
  have hYt : Y.s.tasks.getD ti default = st.s.tasks.getD ti default ∨
      Y.s.tasks.getD ti default = boundToOwn (st.s.tasks.getD ti default) := by
    rw [← hY]
    exact bindMergePull_getD _ ti hti
  have hYlen : ti < Y.s.tasks.length := by
    rw [← hY, bindMergePull_length]
    exact hti
  have hid : (Y.s.tasks.getD ti default).id = (st.s.tasks.getD ti default).id := by
    rcases hYt with h | h <;> rw [h]
  have hruns : (Y.s.tasks.getD ti default).reruns = [] := by
    rcases hYt with h | h <;> rw [h] <;> exact hre
  have hstand' : standing (Y.s.tasks.getD ti default) = Merging := by
    rcases hYt with h | h <;> rw [h] <;> exact hstand
  have hjoin : joinReruns (Y.s.tasks.getD ti default) stale = joinReruns (st.s.tasks.getD ti default) stale := by
    rcases hYt with h | h <;> rw [h] <;> rfl
  have hok' : (stepAt (Y.s.tasks.getD ti default) p).2 = true := by
    rcases hYt with h | h <;> rw [h] <;> exact hok
  have hm' : (stepAt (Y.s.tasks.getD ti default) p).1.phase ≠ Merging := by
    rcases hYt with h | h <;> rw [h] <;> exact hm
  dsimp only
  simp only [hjoin, hp, hruns, List.contains_nil, Bool.false_and, Bool.not_false, Bool.or_true, ↓reduceIte]
  obtain ⟨f, hf, hk, htask, hplace⟩ := oweRerun_put (supersedeReruns Y (Y.s.tasks.getD ti default)) ti
    { withoutReruns (Y.s.tasks.getD ti default) with
      reruns := joinReruns (st.s.tasks.getD ti default) stale, rerunWhy := why } p
    (by rw [Rows.supersedeReruns_tasks]; exact hYlen) (by simpa using hp)
    (by simpa [withoutReruns] using hok') (by simpa [withoutReruns] using hstand')
    (by simpa [withoutReruns] using hm')
  exact ⟨f, hf, hk, by rw [htask]; simpa [withoutReruns] using hid, hplace⟩

/-- The exits of the settle that move no task, where it opens the round at the reviewer's completion (`roundOpens`,
LEGION 2026-12-17 23:07Z, site ii): a round open or stuck (on the merge state or another cause), an approval whose
attestation does not hold (no step running again at the merge), and a rejection of work not on main that returns
nothing. -/
def MovesNothing (st : Stepping) (ti : Nat) (row : Row) («at» : Core.Time) : Prop :=
  let t := st.s.tasks.getD ti default
  let r := reviewRound st.s t row «at»
  r.outcome = .roundOpen ∨ r.outcome = .roundStuck ∨
    r.outcome = .roundApproved ∧ reviewRerun t = false ∧ (approveAttestation st t row).1 = false ∨
    r.outcome = .roundRejected ∧ onMain t = false ∧ (rejectedAttestation st t row).1 = false

/-- G4, the round's wait on GitHub (the owner's ask d5dc55fd, INFRA-6532 2026-12-19: no program wait on GitHub's merge
state; it replaces S3's R7 row "a review round waits on GitHub's merge state" and its 30-minute limit). At every exit of
the reviewer's completion that moves no task (`MovesNothing`), each round obligation the settle opens is the round's
own and keeps the start limit. Since INFRA-6532 spec R7, revised 2026-12-19, a round that waits on GitHub
(`roundWaits`) opens no obligation at all (`openRound`): its next move is GitHub's answer, which the engine asks
(`askMergeState`; CoreDeletions-2's 4acf7572 deleted the core's ask, `waitOnGitHub`); the round that answers nothing
keeps the start limit of its own obligation. Restated for S3's Go c2101c3a (old form: `f.kind = EffectRound →
f.«open».workLimit = ""`): the round effect is gone, and the round's obligation is the generic `EffectOpen` of kind
`round` with the start limit (`roundEffect`, `core/workflow/review.go:546-548`). -/
def RoundNamesNoLimit
    (settle : Stepping → Nat → Row → String → Core.Time → Handoff → Notice → StepRecord → Stepping) : Prop :=
  ∀ st ti row «at» c n w, MovesNothing st ti row «at» →
    let out := settle st ti row byCompletion «at» c n w
    ∀ f ∈ out.effects.drop st.effects.length, f.kind = EffectOpen → f.«open».kind = ObligationRound →
      f.«open».workLimit = Core.StartBound

/-- `settleRound` on a round that is open. -/
theorem settleRound_open (st : Stepping) (ti : Nat) (row : Row) (by_ : String) (at_ : Core.Time) (c : Handoff)
    (n : Notice) (w : StepRecord)
    (ho : (reviewRound st.s (st.s.tasks.getD ti default) row at_).outcome = .roundOpen) :
    settleRound st ti row by_ at_ c n w = roundOpens st ti by_ := by
  have e1 : (RoundOutcome.roundOpen == RoundOutcome.roundRejected) = false := by decide
  have e2 : (RoundOutcome.roundOpen == RoundOutcome.roundApproved) = false := by decide
  have e3 : (RoundOutcome.roundOpen == RoundOutcome.roundStuck) = false := by decide
  unfold settleRound
  simp only [Id.run, ho, e1, e2, e3, Bool.false_eq_true, ↓reduceIte]
  rfl

/-- The open round at the reviewer's completion, due a round, standing and not waiting on GitHub, opens its round
obligation, with the start limit. Restated for INFRA-6532 spec R7, revised 2026-12-19 (changed by the rule): S3's
statement held "whether or not it waits on GitHub"; a waiting round now asks none (`settleRound_open_waits_asks_none`),
and nor does a task whose round no longer stands (`openRound`'s guard). Restated for S3's Go c2101c3a (old form:
`f.kind = EffectRound ∧ f.«open».workLimit = ""`): the round's obligation is the generic Open of kind `round`. -/
theorem settleRound_open_emits_round (st : Stepping) (ti : Nat) (row : Row) (at_ : Core.Time) (c : Handoff)
    (n : Notice) (w : StepRecord)
    (ho : (reviewRound st.s (st.s.tasks.getD ti default) row at_).outcome = .roundOpen)
    (hdue : roundDue st ti = true) (hstands : roundStands (st.s.tasks.getD ti default) = true)
    (hwait : roundWaits st.s (st.s.tasks.getD ti default) = false) :
    ∃ f ∈ (settleRound st ti row byCompletion at_ c n w).effects.drop st.effects.length,
      f.kind = EffectOpen ∧ f.«open».kind = ObligationRound ∧ f.«open».workLimit = Core.StartBound := by
  rw [settleRound_open st ti row byCompletion at_ c n w ho]
  unfold roundOpens
  simp only [beq_self_eq_true, ↓reduceIte]
  rw [openRound_effects]
  simp only [hdue, hstands, hwait, Bool.not_false, Bool.and_self, ↓reduceIte, List.drop_left]
  exact ⟨_, List.mem_singleton_self _, rfl, rfl, rfl⟩

/-- The open round at the reviewer's completion that waits on GitHub asks no round effect: it holds no round
obligation (INFRA-6532 spec R7, revised 2026-12-19: "A round that waits on GitHub's merge-state answer holds no
obligation"). -/
theorem settleRound_open_waits_asks_none (st : Stepping) (ti : Nat) (row : Row) (at_ : Core.Time) (c : Handoff)
    (n : Notice) (w : StepRecord)
    (ho : (reviewRound st.s (st.s.tasks.getD ti default) row at_).outcome = .roundOpen)
    (hwait : roundWaits st.s (st.s.tasks.getD ti default) = true) :
    (settleRound st ti row byCompletion at_ c n w).effects = st.effects := by
  rw [settleRound_open st ti row byCompletion at_ c n w ho]
  unfold roundOpens
  simp only [beq_self_eq_true, ↓reduceIte]
  rw [openRound_effects]
  simp only [hwait, Bool.not_true, Bool.and_false, Bool.false_eq_true, ↓reduceIte]

/-- `settleRound` on a round stuck on the merge state (since c2101c3a through `tellStuck`). -/
theorem settleRound_stuck_merge (st : Stepping) (ti : Nat) (row : Row) (by_ : String) (at_ : Core.Time)
    (c : Handoff) (n : Notice) (w : StepRecord)
    (ho : (reviewRound st.s (st.s.tasks.getD ti default) row at_).outcome = .roundStuck)
    (hc : (reviewRound st.s (st.s.tasks.getD ti default) row at_).cause = .stuckMergeState) :
    settleRound st ti row by_ at_ c n w =
      roundOpens (tellStuckMergeState st (st.s.tasks.getD ti default) row
        (reviewRound st.s (st.s.tasks.getD ti default) row at_) by_) ti by_ := by
  have e1 : (RoundOutcome.roundStuck == RoundOutcome.roundRejected) = false := by decide
  have e2 : (RoundOutcome.roundStuck == RoundOutcome.roundApproved) = false := by decide
  have e3 : (RoundOutcome.roundStuck == RoundOutcome.roundStuck) = true := by decide
  have e4 : (StuckCause.stuckMergeState == StuckCause.stuckMergeState) = true := by decide
  unfold settleRound tellStuck
  simp only [Id.run, ho, hc, e1, e2, e3, e4, Bool.false_eq_true, ↓reduceIte]
  rfl

/-- `settleRound` on an approval whose attestation does not hold, of no step running again at the merge. -/
theorem settleRound_unapproved (st : Stepping) (ti : Nat) (row : Row) (by_ : String) (at_ : Core.Time)
    (c : Handoff) (n : Notice) (w : StepRecord)
    (ho : (reviewRound st.s (st.s.tasks.getD ti default) row at_).outcome = .roundApproved)
    (hrr : reviewRerun (st.s.tasks.getD ti default) = false)
    (ha : (approveAttestation st (st.s.tasks.getD ti default) row).1 = false) :
    settleRound st ti row by_ at_ c n w =
      roundOpens (approveAttestation st (st.s.tasks.getD ti default) row).2 ti by_ := by
  have e1 : (RoundOutcome.roundApproved == RoundOutcome.roundRejected) = false := by decide
  have e2 : (RoundOutcome.roundApproved == RoundOutcome.roundApproved) = true := by decide
  unfold settleRound
  simp only [Id.run, ho, e1, e2, hrr, Bool.false_eq_true, ↓reduceIte]
  generalize approveAttestation st (st.s.tasks.getD ti default) row = p at ha ⊢
  obtain ⟨b, st'⟩ := p
  dsimp only at ha ⊢
  subst ha
  rfl

/-- `settleRound` on a rejection of work not on main that returns nothing. -/
theorem settleRound_unreturned (st : Stepping) (ti : Nat) (row : Row) (by_ : String) (at_ : Core.Time)
    (c : Handoff) (n : Notice) (w : StepRecord)
    (ho : (reviewRound st.s (st.s.tasks.getD ti default) row at_).outcome = .roundRejected)
    (hon : onMain (st.s.tasks.getD ti default) = false)
    (hr : (rejectedAttestation st (st.s.tasks.getD ti default) row).1 = false) :
    settleRound st ti row by_ at_ c n w =
      roundOpens (tellRejection (rejectedAttestation st (st.s.tasks.getD ti default) row).2
        (st.s.tasks.getD ti default) row (reviewRound st.s (st.s.tasks.getD ti default) row at_).other by_) ti by_ := by
  unfold settleRound
  simp only [Id.run, ho, hon, beq_self_eq_true, Bool.false_eq_true, ↓reduceIte]
  generalize rejectedAttestation st (st.s.tasks.getD ti default) row = p at hr ⊢
  obtain ⟨b, st'⟩ := p
  dsimp only at hr ⊢
  subst hr
  rfl

/-! ## G5: work merged to main is never sent back by the round -/

/-- INFRA-3570 R7 ("A task whose work is already on main does not return ... its step passes"); R27, "Work on main";
N4. A rejection of the round of a task whose work is on main (`onMain`) sends it back nowhere: its count of returns does
not grow (a return is `returnWork`, which adds one to `pass`), and no run ends `failed` (`returnWork` ends the run
failed). Restated from the brief with `w.result ≠ ResultFailed`: see `settleRound_keeps_merged_work`. -/
def SettleKeepsMergedWork
    (settle : Stepping → Nat → Row → String → Core.Time → Handoff → Notice → StepRecord → Stepping) : Prop :=
  ∀ st ti row by_ «at» c n w,
    let t := st.s.tasks.getD ti default
    let r := reviewRound st.s t row «at»
    ti < st.s.tasks.length → r.outcome = .roundRejected → onMain t = true → w.result ≠ ResultFailed →
    ((settle st ti row by_ «at» c n w).s.tasks.getD ti default).pass = t.pass ∧
    ∀ f ∈ (settle st ti row by_ «at» c n w).effects.drop st.effects.length,
      ¬ (f.kind = EffectEndStep ∧ f.step.result = ResultFailed)

/-- N4 as LEGION confirmed it (2026-12-18 07:39Z), with the order of 15:32Z: a request for changes on work that is on
main tells the reviewer that the failure is main's (`tellRejection`), and at the reviewer's completion the step passes;
at any other fact nothing moves (8594292a, Go `review.go:411-420` at ee7c1f79: main's engine applied no such
rejection). At a review step that runs again in place at the merge, "its step passes" is that run passing
(`rerunPassed`), so the next stale step runs and the merger is told once they all passed; elsewhere the task moves
on. -/
theorem settleRound_onMain (st : Stepping) (ti : Nat) (row : Row) (by_ : String) (at_ : Core.Time) (c : Handoff)
    (n : Notice) (w : StepRecord)
    (hr : (reviewRound st.s (st.s.tasks.getD ti default) row at_).outcome = .roundRejected)
    (hon : onMain (st.s.tasks.getD ti default) = true) :
    settleRound st ti row by_ at_ c n w =
      (let t := st.s.tasks.getD ti default
       let told := tellRejection st t row (reviewRound st.s t row at_).other by_
       if by_ != byCompletion then told
       else if reviewRerun t then rerunPassed told ti (rolePlace t Reviewer) w else moveOn told ti c n w) := by
  unfold settleRound
  simp only [Id.run, hr, hon, beq_self_eq_true, ↓reduceIte]
  cases hb : (by_ != byCompletion) <;> cases hrr : reviewRerun (st.s.tasks.getD ti default) <;>
    simp only [hb, hrr, Bool.false_eq_true, ↓reduceIte] <;> rfl

/-! ### A frame through the copy's functions, by the head of each term

`Adds a b`: `b`'s effects are `a`'s and more, none a failed `end_step`. `Keys a b`: each task of `b` keeps the key of
`a`'s at its index (`Rows.key`: id, place, count of returns, line). Each holds of a function of the copy where it holds
of each function the copy calls there; `frame_step` takes one step by the head of the term, the pattern of
`C5Settle.lean`'s `adds_step`, which this module does not import. -/

/-- A failed `end_step`: the end of a run whose work returns (`returnWork`). -/
def FailedEnd (f : Effect) : Prop := f.kind = EffectEndStep ∧ f.step.result = ResultFailed

def Adds (a b : Stepping) : Prop := ∃ l, b.effects = a.effects ++ l ∧ ∀ f ∈ l, ¬ FailedEnd f

def KeysKept (a b : List Task) : Prop := b.length = a.length ∧ ∀ j, key (b.getD j default) = key (a.getD j default)

def Keys (a b : Stepping) : Prop := KeysKept a.s.tasks b.s.tasks

/-- The round's own obligation (`roundEffect`): an Open of kind `round`. -/
def IsRoundOpen (f : Effect) : Prop := f.kind = EffectOpen ∧ f.«open».kind = ObligationRound

/-- `b`'s effects are `a`'s and more, none of them the round's own Open (`openRound`'s). Restated for S3's Go c2101c3a
(old form: `f.kind ≠ EffectRound`): the round effect is gone with c2101c3a, and the round's obligation is the generic
Open of kind `round`. -/
def NoRound (a b : Stepping) : Prop := ∃ l, b.effects = a.effects ++ l ∧ ∀ f ∈ l, ¬ IsRoundOpen f

/-- The predicate `Q` of the stepping a `Bool × Stepping` helper returns. -/
def OnP (Q : Stepping → Prop) (p : Bool × Stepping) : Prop := Q p.2

def OnStep (Q : Stepping → Prop) : ForInStep Stepping → Prop
  | .yield y => Q y
  | .done y => Q y

def OnStepM (Q : Stepping → Prop) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Q z.1
  | .done z => Q z.1

def OptOn (Q : Stepping → Prop) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → OnP Q r

def OptOnStep (Q : Stepping → Prop) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptOn Q z.1
  | .done z => OptOn Q z.1

theorem on_ite {Q : Stepping → Prop} {x y : Stepping} {c : Prop} [Decidable c] (hx : Q x) (hy : Q y) :
    Q (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem on_bind {Q : Stepping → Prop} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : Q m)
    (hk : ∀ y, Q y → Q (k y)) : Q (m >>= k) := hk _ hm

theorem onP_bind {Q : Stepping → Prop} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : Q m)
    (hk : ∀ y, Q y → OnP Q (k y)) : OnP Q (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem on_pure {Q : Stepping → Prop} {x : Stepping} (h : Q x) : Q (Pure.pure x : Id Stepping) := h

theorem on_run {Q : Stepping → Prop} {x : Id Stepping} (h : Q x) : Q (Id.run x) := h

theorem onP_run {Q : Stepping → Prop} {x : Id (Bool × Stepping)} (h : OnP Q x) : OnP Q (Id.run x) := h

theorem onP_pure {Q : Stepping → Prop} {x : Stepping} {b : Bool} (h : Q x) :
    OnP Q (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem onP_mk {Q : Stepping → Prop} {x : Stepping} {b : Bool} (h : Q x) : OnP Q (b, x) := h

theorem onP_ite {Q : Stepping → Prop} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : OnP Q x)
    (hy : OnP Q y) : OnP Q (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem on_forIn {α : Type} {Q : Stepping → Prop} {init : Stepping} {l : List α}
    {f : α → Stepping → Id (ForInStep Stepping)} (h0 : Q init) (hf : ∀ x ∈ l, ∀ y, Q y → OnStep Q (f x y)) :
    Q (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem on_forIn_range {Q : Stepping → Prop} {init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : Q init) (hf : ∀ x, ∀ y, Q y → OnStep Q (f x y)) : Q (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact on_forIn h0 fun x _ y hy => hf x y hy

theorem on_forIn_fst {α β : Type} {Q : Stepping → Prop} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Q init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, Q y.1 → OnStepM Q (f x y)) : Q (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem on_bind_fst {β : Type} {Q : Stepping → Prop} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : Q (Id.run m).1) (hk : ∀ y : Stepping × β, Q y.1 → Q (k y)) : Q (m >>= k : Id Stepping) := hk _ hm

/-- A bind of data no stepping reads: the predicate of the continuation at every value. -/
theorem on_bind_data {α : Type} {Q : Stepping → Prop} {m : Id α} {k : α → Id Stepping} (hk : ∀ y, Q (k y)) :
    Q (m >>= k) := hk _

theorem onP_bind_data {α : Type} {Q : Stepping → Prop} {m : Id α} {k : α → Id (Bool × Stepping)}
    (hk : ∀ y, OnP Q (k y)) : OnP Q (m >>= k : Id (Bool × Stepping)) := hk _

theorem onStep_bind_data {α : Type} {Q : Stepping → Prop} {m : Id α} {k : α → Id (ForInStep Stepping)}
    (hk : ∀ y, OnStep Q (k y)) : OnStep Q (m >>= k : Id (ForInStep Stepping)) := hk _

theorem onStepM_yield {β : Type} {Q : Stepping → Prop} {x : Stepping} {b : β} (h : Q x) :
    OnStepM Q (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem onStepM_done {β : Type} {Q : Stepping → Prop} {x : Stepping} {b : β} (h : Q x) :
    OnStepM Q (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem onStepM_yield_var {β : Type} {Q : Stepping → Prop} {y : Stepping × β} (h : Q y.1) :
    OnStepM Q (Pure.pure (ForInStep.yield y) : Id _) := h

theorem onStepM_done_var {β : Type} {Q : Stepping → Prop} {y : Stepping × β} (h : Q y.1) :
    OnStepM Q (Pure.pure (ForInStep.done y) : Id _) := h

theorem onStep_bind {Q : Stepping → Prop} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)} (hm : Q m)
    (hk : ∀ y, Q y → OnStep Q (k y)) : OnStep Q (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem onStep_yield {Q : Stepping → Prop} {y : Stepping} (h : Q y) :
    OnStep Q (Pure.pure (ForInStep.yield y) : Id _) := h

theorem onStep_done {Q : Stepping → Prop} {y : Stepping} (h : Q y) : OnStep Q (Pure.pure (ForInStep.done y) : Id _) := h

theorem onStep_ite {Q : Stepping → Prop} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : OnStep Q x)
    (hy : OnStep Q y) : OnStep Q (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optOn_forIn {α β : Type} {Q : Stepping → Prop} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))} (h0 : OptOn Q init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptOn Q y.1 → OptOnStep Q (f x y)) :
    OptOn Q (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem onP_bind_early {β : Type} {Q : Stepping → Prop} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptOn Q (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptOn Q y.1 → OnP Q (k y)) : OnP Q (m >>= k : Id (Bool × Stepping)) :=
  hk _ hm

theorem optOnStep_done {β : Type} {Q : Stepping → Prop} {x : Stepping} {b : Bool} {c : β} (h : Q x) :
    OptOnStep Q (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optOnStep_yield_none {β : Type} {Q : Stepping → Prop} {c : β} :
    OptOnStep Q (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optOnStep_yield_same {β : Type} {Q : Stepping → Prop} {o : Option (Bool × Stepping)} {c : β} (h : OptOn Q o) :
    OptOnStep Q (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optOn_some {Q : Stepping → Prop} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptOn Q o)
    (hr : o = some r) : OnP Q (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optOn_none {Q : Stepping → Prop} : OptOn Q none := by
  intro r hr
  cases hr

theorem ite_app {α β : Type} {p : Prop} [Decidable p] (f : α → β) (a b : α) :
    (if p then f a else f b) = f (if p then a else b) := by
  split <;> rfl

theorem ite_app2 {α γ β : Type} {p : Prop} [Decidable p] (f : α → γ → β) (a a' : α) (b b' : γ) :
    (if p then f a b else f a' b') = f (if p then a else a') (if p then b else b') := by
  split <;> rfl

open Lean Meta in
/-- Substitutes a `have` whose value is no function: the copy's data, not its join points (`ProofsBase.lean`). -/
simproc_decl zetaData (_) := fun e => do
  let .letE _ _ v b _ := e | return .continue
  if v.isLambda then return .continue
  return .visit { expr := b.instantiate1 v }

open Lean Meta in
/-- A `match` with one alternative on a pair, as the alternative of the pair's projections (`C5Reach.lean`). -/
simproc_decl pairMatch (_) := fun e => do
  let some app ← matchMatcherApp? e | return .continue
  unless app.alts.size == 1 && app.discrs.size == 1 do return .continue
  let d := app.discrs[0]!
  let ty ← whnf (← inferType d)
  unless ty.isAppOfArity ``Prod 2 do return .continue
  let n := app.altNumParams[0]!
  let nested := (← whnf ty.appArg!).isAppOfArity ``Prod 2
  let args : Array Expr :=
    if n == 2 then #[.proj ``Prod 0 d, .proj ``Prod 1 d]
    else if n == 3 && nested then #[.proj ``Prod 0 d, .proj ``Prod 0 (.proj ``Prod 1 d), .proj ``Prod 1 (.proj ``Prod 1 d)]
    else #[]
  if args.isEmpty then return .continue
  let body := app.alts[0]!.beta args
  return .visit { expr := mkAppN body app.remaining }

/-- Unfold one function and normalize its body for `frame_step`. -/
macro "frame_unfold" "[" ls:Lean.Parser.Tactic.simpLemma,* "]" : tactic => `(tactic| (
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, $ls,*]))

open Lean Elab Tactic Meta in
/-- Names `pre` the stepping an entry's withdrawal (`mootOwed`) reads, with `hpre` its definition, so the branches of
the entry do not copy it (`C5.lean`'s `gen_pre`). -/
elab "frame_pre" : tactic => withMainContext do
  let tgt ← instantiateMVars (← getMainTarget)
  let some app := tgt.find? (fun x => x.isAppOfArity ``Workflow.mootOwed 3 && !(x.getArg! 0).isFVar)
    | throwError "frame_pre: no withdrawal of a computed stepping"
  let a ← Lean.Elab.Term.exprToSyntax (app.getArg! 0)
  let pre := mkIdent `pre
  let hpre := mkIdent `hpre
  evalTactic (← `(tactic| generalize $hpre:ident : $a = $pre:ident))

theorem not_failed_of_kind {f : Effect} (h : f.kind ≠ EffectEndStep) : ¬ FailedEnd f := fun hf => h hf.1

theorem not_failed_of_result {f : Effect} (h : f.step.result ≠ ResultFailed) : ¬ FailedEnd f := fun hf => h hf.2

theorem KeysKept.refl (a : List Task) : KeysKept a a := ⟨rfl, fun _ => rfl⟩

theorem KeysKept.trans {a b c : List Task} (h1 : KeysKept a b) (h2 : KeysKept b c) : KeysKept a c :=
  ⟨h2.1.trans h1.1, fun j => (h2.2 j).trans (h1.2 j)⟩

theorem KeysKept.put {a : List Task} {k : Nat} {u : Task} (h : key u = key (a.getD k default)) :
    KeysKept a (putTask a k u) :=
  ⟨(Frame.put h).1, (Frame.put h).key_eq⟩

/-- Closes `r ≠ ResultFailed` for the result of a step record the copy builds: a literal, a known result, or either
in each branch of an `if`. -/
macro "frame_result" : tactic => `(tactic| first
  | decide
  | assumption
  | (split <;> ((try dsimp only); first | decide | assumption)))

/-- Closes the side goal of an effect `frame_step` emits: none for `Keys`; for `Adds`, the effect is no failed
`end_step`, by its literal kind, or by a result that is a literal other than `failed` or known not `failed`; for
`NoRound`, its literal kind is not the round effect's. -/
macro "frame_effect" : tactic => `(tactic| first
  | exact True.intro
  | exact not_failed_of_kind (by (try dsimp only); decide)
  | exact not_failed_of_result (by (try dsimp only); frame_result)
  | ((try dsimp only); decide))

/-- The key of a task written back: the same, in each branch of an `if`, or once the functions that write no task
are read through. -/
macro "frame_key" : tactic => `(tactic| first
  | rfl
  | (split <;> rfl)
  | (simp only [forgetRunningAgent_tasks, mootOwed_tasks] <;> first | rfl | (split <;> rfl)))

open Lean Elab Tactic Meta in
/-- Closes the side goal of a record update `frame_step` meets: none for `Adds`; for `Keys`, the tasks it writes keep
each key: the same tasks, or one task written back at its index (`putTask`) with its key. -/
elab "frame_side" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isConstOf ``True then
    evalTactic (← `(tactic| exact True.intro))
    return
  unless tgt.isAppOf ``Workflow.Round.KeysKept do throwError "frame_side: no side goal {tgt}"
  let b ← whnfR tgt.appArg!.consumeMData
  if b.isAppOf ``Workflow.putTask then
    evalTactic (← `(tactic| (refine KeysKept.put ?_; frame_key)))
  else
    evalTactic (← `(tactic| exact KeysKept.refl _))

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `Adds` or `Keys`, or of `OnP`, `OnStep`, `OnStepM`, `OptOn` or `OptOnStep` of one, by the head of the
term the goal names, with the lemma `Adds.f` or `Keys.f` for each function `f` of the copy. -/
elab "frame_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "frame_step: no step for the goal {tgt}"
  let head := tgt.getAppFn.constName?
  let kind : Nat :=
    if head == some ``Workflow.Round.OnP then 1
    else if head == some ``Workflow.Round.OnStep then 2
    else if head == some ``Workflow.Round.OnStepM then 3
    else if head == some ``Workflow.Round.OptOn then 4
    else if head == some ``Workflow.Round.OptOnStep then 5
    else 0
  let Q := if kind == 0 then tgt.appFn! else tgt.getArg! 0
  let some fam := Q.getAppFn.constName? | throwError "frame_step: no family for {Q}"
  unless fam == ``Workflow.Round.Adds || fam == ``Workflow.Round.Keys || fam == ``Workflow.Round.NoRound do
    throwError "frame_step: no family {fam}"
  let qs ← Term.exprToSyntax Q
  let lemmaOf (c : Name) : Ident := mkIdent (Name.str fam c.componentsRev.head!.toString)
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if kind == 4 then
    evalTactic (← `(tactic| first | exact optOn_none | apply optOn_forIn))
    return
  if kind == 3 then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply onStepM_done_var; assumption) | apply onStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply onStepM_yield_var; assumption) | apply onStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if kind == 5 then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optOnStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optOnStep_yield_none | apply optOnStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if kind == 0 then `(tactic| first | refine on_ite (Q := $qs) ?_ ?_ | split)
      else if kind == 1 then `(tactic| first | refine onP_ite (Q := $qs) ?_ ?_ | split)
      else if kind == 2 then `(tactic| first | refine onStep_ite (Q := $qs) ?_ ?_ | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        -- The bound value's type chooses the lemma: a failed unification of another would reduce the copy's
        -- functions in search of a match. A stepping; a stepping in a loop's state; an early return of a loop; or
        -- data, which no stepping reads.
        let bound := (x.getArg! 2).consumeMData
        let plain := bound.isConstOf ``Workflow.Stepping
        let pairSt := bound.isAppOfArity ``Prod 2 && (bound.getArg! 0).isConstOf ``Workflow.Stepping
        let early := bound.isAppOfArity ``Prod 2 && (bound.getArg! 0).isAppOf ``Option
        if kind == 1 then
          if plain then `(tactic| refine onP_bind (Q := $qs) ?_ ?_)
          else if early then `(tactic| refine onP_bind_early (Q := $qs) ?_ ?_)
          else `(tactic| refine onP_bind_data (Q := $qs) ?_)
        else if kind == 2 then
          if plain then `(tactic| refine onStep_bind (Q := $qs) ?_ ?_)
          else `(tactic| refine onStep_bind_data (Q := $qs) ?_)
        else if plain then `(tactic| refine on_bind (Q := $qs) ?_ ?_)
        else if pairSt then `(tactic| refine on_bind_fst (Q := $qs) ?_ ?_)
        else `(tactic| refine on_bind_data (Q := $qs) ?_)
      else if c == ``ForIn.forIn then
        `(tactic| first | refine on_forIn (Q := $qs) ?_ ?_ | refine on_forIn_range (Q := $qs) ?_ ?_)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| refine on_forIn_fst (Q := $qs) ?_ ?_)
      else if c == ``Id.run then
        if kind == 1 then `(tactic| refine onP_run (Q := $qs) ?_) else `(tactic| refine on_run (Q := $qs) ?_)
      else if c == ``Pure.pure then
        if kind == 2 then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| refine onStep_yield (Q := $qs) ?_)
          | _ => `(tactic| refine onStep_done (Q := $qs) ?_)
        else if kind == 1 then
          if x.appArg!.isFVar then `(tactic| (apply optOn_some <;> assumption))
          else `(tactic| refine onP_pure (Q := $qs) ?_)
        else `(tactic| refine on_pure (Q := $qs) ?_)
      else if c == ``Prod.mk then `(tactic| refine onP_mk (Q := $qs) ?_)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit =>
          let l := lemmaOf ``Workflow.emit
          `(tactic| (refine $l ?_ ?_; rotate_left; frame_effect))
        | some c' =>
          let l := lemmaOf c'
          `(tactic| (show OnP $qs _; apply $l))
        | none => throwError "frame_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        let l := lemmaOf ``Workflow.Stepping.mk
        `(tactic| (refine $l ?_ rfl ?_; rotate_left; frame_side))
      else if c == ``Workflow.owe then
        let l := lemmaOf ``Workflow.owe
        `(tactic| refine $l rfl ?_)
      else do
        let l := lemmaOf c
        `(tactic| apply $l)
    | none => throwError "frame_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### `Adds`: the functions a passing step calls -/

theorem Adds.refl (a : Stepping) : Adds a a := ⟨[], by rw [List.append_nil], by simp⟩

theorem Adds.trans {a b c : Stepping} (h1 : Adds a b) (h2 : Adds b c) : Adds a c := by
  obtain ⟨l1, e1, n1⟩ := h1
  obtain ⟨l2, e2, n2⟩ := h2
  exact ⟨l1 ++ l2, by rw [e2, e1, List.append_assoc], fun f hf => (List.mem_append.mp hf).elim (n1 f) (n2 f)⟩

theorem Adds.of_effects {a x y : Stepping} (h : Adds a x) (he : y.effects = x.effects) : Adds a y :=
  h.trans ⟨[], by rw [he, List.append_nil], by simp⟩

theorem Adds.emit {a x : Stepping} {f : Effect} (h : Adds a x) (hf : ¬ FailedEnd f) : Adds a (emit x f).2 :=
  h.trans ⟨[{ f with id := x.s.lastEffect + 1 }], rfl, by
    intro g hg
    rw [List.mem_singleton] at hg
    subst hg
    exact hf⟩

theorem Adds.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : Adds a x) (he : E = x.effects)
    (_ : True) : Adds a { s := S, effects := E, «at» := t } :=
  h.of_effects he

theorem Adds.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Adds a x) :
    Adds a (mootOwed x m by_) := by
  obtain ⟨ow, L, ms, he, hms⟩ := EnterExact.mootOwed_eq x m by_
  rw [he]
  refine h.trans ⟨ms, rfl, fun f hf => ?_⟩
  obtain ⟨o, -, -, hx⟩ := hms f hf
  exact not_failed_of_kind (by rw [hx]; exact (by decide : EffectMoot ≠ EffectEndStep))

theorem Adds.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Adds a x) :
    Adds a (mootAgentTask x task by_) := by
  rw [EnterExact.mootAgentTask_spec]
  refine h.trans ⟨_, rfl, fun f hf => ?_⟩
  obtain ⟨w, -, -, -, hx⟩ := EnterExact.startWithdrawals_spec _ _ _ _ _ _ f hf
  exact not_failed_of_kind (by rw [hx]; exact (by decide : EffectMoot ≠ EffectEndStep))

theorem Adds.forgetRunningAgent {a x : Stepping} {task : String} (h : Adds a x) :
    Adds a (forgetRunningAgent x task) := by
  obtain ⟨ra, hra, -⟩ := EnterExact.forget_eq x task
  rw [hra]
  exact h

theorem Adds.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Adds a x) :
    Adds a (rememberRunningAgent x t step claim) := by
  obtain ⟨ra, hra⟩ := EnterExact.remember_eq x t step claim
  rw [hra]
  exact h

theorem Adds.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : Adds a x) :
    Adds a (rememberHeldRetroAgent x task) := by
  obtain ⟨ra, hra⟩ := EnterExact.rememberHeld_eq x task
  rw [hra]
  exact h

theorem Adds.tellEnded {a x : Stepping} {n : Notice} (h : Adds a x) : Adds a (tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact Adds.emit h (not_failed_of_kind (show EffectNotice ≠ EffectEndStep by decide))
  · exact h

theorem Adds.owe {a x : Stepping} {kind : EffectKind} {o : Owe} (hk : kind = EffectOweTask) (h : Adds a x) :
    Adds a (owe x kind o) := by
  subst hk
  frame_unfold [Workflow.owe]
  repeat' frame_step

theorem Adds.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Adds a x) :
    Adds a (holdRetro x ti t hold n) := by
  frame_unfold [Workflow.holdRetro]
  repeat' frame_step

theorem Adds.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {reason : String}
    {n : Notice} (h : Adds a x) : Adds a (awaitChildren x ti t mb c reason n) := by
  frame_unfold [Workflow.awaitChildren]
  repeat' frame_step

theorem Adds.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {n : Notice}
    (h : Adds a x) : OnP (Adds a) (holdsStart x t mb c reason n) := by
  frame_unfold [Workflow.holdsStart]
  repeat' frame_step

theorem Adds.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : Adds a x) : Adds a (waitAgent x t step start since) := by
  frame_unfold [Workflow.waitAgent]
  repeat' frame_step

theorem Adds.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice} (h : Adds a x) :
    Adds a (takeMerge x t step claim n) := by
  frame_unfold [Workflow.takeMerge]
  repeat' frame_step

theorem Adds.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : Adds a x) :
    Adds a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  frame_unfold [Workflow.enterReady]
  dsimp only
  frame_pre
  have hp : Adds a pre := by
    subst hpre
    repeat' frame_step
  clear hpre
  repeat' frame_step

theorem Adds.tellMerger {a x : Stepping} {ti : Nat} (h : Adds a x) : Adds a (tellMerger x ti) := by
  frame_unfold [Workflow.tellMerger]
  repeat' frame_step

theorem Adds.holdRerun {a x : Stepping} {view : Task} {step : LineStep} {claim reason : String} (h : Adds a x) :
    Adds a (holdRerun x view step claim reason) := by
  frame_unfold [Workflow.holdRerun]
  repeat' frame_step

theorem Adds.rerunStart {a x : Stepping} {view : Task} {step : LineStep} {claim reason : String} (h : Adds a x) :
    Adds a (rerunStart x view step claim reason) := by
  frame_unfold [Workflow.rerunStart]
  repeat' frame_step

theorem Adds.oweRerun {a x : Stepping} {ti : Nat} (h : Adds a x) : Adds a (oweRerun x ti) := by
  frame_unfold [Workflow.oweRerun]
  repeat' frame_step

theorem Adds.afterEntry {a x : Stepping} {t : Task} {step : LineStep} (h : Adds a x) :
    Adds a (afterEntry x t step) := by
  frame_unfold [Workflow.afterEntry]
  repeat' frame_step

theorem Adds.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : Adds a x) : Adds a (enter x t movedBack carried reason ended) := by
  frame_unfold [Workflow.enter]
  repeat' frame_step

theorem Adds.waitAttestation {a x : Stepping} {ti : Nat} (h : Adds a x) : Adds a (waitAttestation x ti) := by
  frame_unfold [Workflow.waitAttestation]
  repeat' frame_step

theorem Adds.tellInputHead {a x : Stepping} {input source verdict head : String} (h : Adds a x) :
    Adds a (tellInputHead x input source verdict head) := by
  frame_unfold [Workflow.tellInputHead]
  repeat' frame_step

theorem Adds.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : Adds a x) :
    Adds a (queueAttestationRead x s' t) := by
  frame_unfold [Workflow.queueAttestationRead]
  repeat' frame_step

theorem Adds.finishPass {a x : Stepping} (h : Adds a x) : Adds a (finishPass x) := by
  frame_unfold [Workflow.finishPass]
  repeat' frame_step

theorem Adds.finishRounds {a : Stepping} : ∀ {n : Nat} {x : Stepping}, Adds a x → Adds a (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := Adds.finishPass h
    dsimp only
    split
    · exact h1
    · exact Adds.finishRounds h1

theorem Adds.finishAttested {a x : Stepping} (h : Adds a x) : Adds a (finishAttested x) := Adds.finishRounds h

theorem Adds.mergeAttested {a x : Stepping} {ti : Nat} (h : Adds a x) : OnP (Adds a) (mergeAttested x ti) := by
  frame_unfold [Workflow.mergeAttested]
  repeat' frame_step

theorem Adds.passAttested {a x : Stepping} {ti : Nat} (h : Adds a x) : OnP (Adds a) (passAttested x ti) := by
  frame_unfold [Workflow.passAttested]
  repeat' frame_step

/-- The move on (`moveOnWithApproval`) of a run whose record names no failed result ends it so, and its approval binding
(`EffectBindApproval`, since c2101c3a) is no failed `end_step`. -/
theorem Adds.moveOnWithApproval {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} {pull : Int64} (hw : w.result ≠ ResultFailed) (h : Adds a x) :
    Adds a (moveOnWithApproval x ti c n w head pull) := by
  frame_unfold [Workflow.moveOnWithApproval]
  repeat' frame_step

theorem Adds.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (hw : w.result ≠ ResultFailed) (h : Adds a x) : Adds a (moveOn x ti c n w) :=
  Adds.moveOnWithApproval hw h

theorem Adds.tellReviewerOnce {a x : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String} {prompt : Bool}
    {words : String → String → String} (h : Adds a x) : Adds a (tellReviewerOnce x t row other kind prompt words) := by
  frame_unfold [Workflow.tellReviewerOnce]
  repeat' frame_step

theorem Adds.tellClarification {a x : Stepping} {t : Task} {row : Row} {inputs : List String} (h : Adds a x) :
    Adds a (tellClarification x t row inputs) := by
  frame_unfold [Workflow.tellClarification]
  repeat' frame_step

theorem Adds.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} {by_ : String} (h : Adds a x) :
    Adds a (tellRejection x t row other by_) := by
  frame_unfold [Workflow.tellRejection]
  repeat' frame_step

/-- A stale step's pass at the merge (`rerunPassed`) ends its run passed: it adds no failed `end_step`. -/
theorem Adds.rerunPassed {a x : Stepping} {ti : Nat} {place : Int64} {w : StepRecord} (h : Adds a x) :
    Adds a (rerunPassed x ti place w) := by
  frame_unfold [Workflow.rerunPassed]
  repeat' frame_step

/-- A stale step's pass at the merge keeps the count of returns of its task: it writes only the task's reruns, and the
take of a merge already made (bc1627a4) only its state. -/
theorem rerunPassed_pass (st : Stepping) (ti : Nat) (place : Int64) (w : StepRecord)
    (hti : ti < st.s.tasks.length) :
    ((rerunPassed st ti place w).s.tasks.getD ti default).pass = (st.s.tasks.getD ti default).pass := by
  have hP : (putTask st.s.tasks ti (Rows.passedRerun st ti)).getD ti default = Rows.passedRerun st ti := by
    simp [putTask, List.getD_eq_getElem?_getD, hti]
  rcases Rows.rerunPassed_tasks st ti place w with e | e | ⟨-, -, e⟩
  · rw [e]
  · rw [e, hP]; rfl
  · rw [e]
    generalize (taskIndex (putTask st.s.tasks ti (Rows.passedRerun st ti)) (Rows.passedRerun st ti).id).1 = k
    by_cases hk : k = ti
    · subst hk
      simp [putTask, List.getD_eq_getElem?_getD, hti, Rows.passedRerun]
    · simp only [putTask] at hP ⊢
      rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hk, ← List.getD_eq_getElem?_getD, hP]
      rfl

/-! ### `Keys`: the functions of the merge's gate and of the reviewer's tell -/

theorem Keys.refl (a : Stepping) : Keys a a := KeysKept.refl _

theorem Keys.emit {a x : Stepping} {f : Effect} (h : Keys a x) (_ : True) : Keys a (emit x f).2 := h

theorem Keys.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : Keys a x) (_ : E = x.effects)
    (hs : KeysKept x.s.tasks S.tasks) : Keys a { s := S, effects := E, «at» := t } :=
  KeysKept.trans h hs

theorem Keys.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : Keys a x) :
    Keys a (mootOwed x m by_) := by
  unfold Keys
  rw [mootOwed_tasks]
  exact h

theorem Keys.forgetRunningAgent {a x : Stepping} {task : String} (h : Keys a x) :
    Keys a (forgetRunningAgent x task) := by
  unfold Keys
  rw [forgetRunningAgent_tasks]
  exact h

theorem Keys.waitAttestation {a x : Stepping} {ti : Nat} (h : Keys a x) : Keys a (waitAttestation x ti) := by
  frame_unfold [Workflow.waitAttestation]
  repeat' frame_step

theorem Keys.tellInputHead {a x : Stepping} {input source verdict head : String} (h : Keys a x) :
    Keys a (tellInputHead x input source verdict head) := by
  frame_unfold [Workflow.tellInputHead]
  repeat' frame_step

theorem Keys.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : Keys a x) :
    Keys a (queueAttestationRead x s' t) := by
  frame_unfold [Workflow.queueAttestationRead]
  repeat' frame_step

theorem Keys.finishPass {a x : Stepping} (h : Keys a x) : Keys a (finishPass x) := by
  frame_unfold [Workflow.finishPass]
  repeat' frame_step

theorem Keys.finishRounds {a : Stepping} : ∀ {n : Nat} {x : Stepping}, Keys a x → Keys a (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := Keys.finishPass h
    dsimp only
    split
    · exact h1
    · exact Keys.finishRounds h1

theorem Keys.finishAttested {a x : Stepping} (h : Keys a x) : Keys a (finishAttested x) := Keys.finishRounds h

theorem Keys.mergeAttested {a x : Stepping} {ti : Nat} (h : Keys a x) : OnP (Keys a) (mergeAttested x ti) := by
  frame_unfold [Workflow.mergeAttested]
  repeat' frame_step

theorem Keys.trans {a b c : Stepping} (h1 : Keys a b) (h2 : Keys b c) : Keys a c := KeysKept.trans h1 h2

/-! `passAttested` read in two parts, as `ProofsSettle.lean` reads it (which this module does not import): the pass
recorded on the task, then the merge's gate. Its whole body, the task's fields substituted, is too large for
`frame_step`. -/

/-- `passAttested`'s first part: the task with the pass recorded, and whether its wait changed. -/
def passRecorded (st : Stepping) (ti : Nat) : Task × Bool := Id.run do
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let mut head := row.commit
    if step.phase == Reviewing && row.decision.state == DecisionApproved then
      head := row.decision.head
    if head == "" && t.pullState != "" then
      head := t.pullHead
    if implemented || !implements t then
      t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
    t := { t with joinedHead := head }
    changed := true
  return (t, changed)

/-- `passAttested`'s second part: the merge's gate, then the wait left behind. -/
def passGate (st : Stepping) (ti : Nat) (lastStep : Bool) (t : Task) (changed : Bool) : Bool × Stepping := Id.run do
  let mut st := st
  let mut t := t
  let mut changed := changed
  if st.s.attests && merges t && lastStep && t.«at» < Int64.ofNat t.line.length then
    st := { st with s.tasks := putTask st.s.tasks ti t }
    let (attested, st') := mergeAttested st ti
    st := st'
    if !attested then
      return (true, waitAttestation st ti)
    t := st.s.tasks.getD ti default
    changed := t.wait != ""
  if changed then
    t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
  return (false, st)

def lastStepOf (t : Task) : Bool := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)

/-- `passAttested`'s first part, then `k` of the task and whether its wait changed. -/
def recordThen {α : Type} (st : Stepping) (ti : Nat) (k : Task → Bool → α) : α := Id.run do
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  let mut changed := t.wait != ""
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let step := (stepAt t t.«at»).1
    let row := rowAt st.s.rows t.id t.«at» step.role
    let mut head := row.commit
    if step.phase == Reviewing && row.decision.state == DecisionApproved then
      head := row.decision.head
    if head == "" && t.pullState != "" then
      head := t.pullHead
    if implemented || !implements t then
      t := { t with passedHead := head, passedHeadOnMain := t.passedHeadOnMain && head == t.passedHead }
    t := { t with joinedHead := head }
    changed := true
  return k t changed

theorem recordThen_eq {α : Type} (st : Stepping) (ti : Nat) (k : Task → Bool → α) :
    recordThen st ti k = k (passRecorded st ti).1 (passRecorded st ti).2 := by
  unfold recordThen passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> rfl
  · rfl

theorem passAttested_eq (st : Stepping) (ti : Nat) :
    passAttested st ti = recordThen st ti (passGate st ti (lastStepOf (st.s.tasks.getD ti default))) := by
  unfold passAttested recordThen passGate lastStepOf
  rfl

/-- The pass recorded keeps the task's key. -/
theorem passRecorded_key (st : Stepping) (ti : Nat) :
    key (passRecorded st ti).1 = key (st.s.tasks.getD ti default) := by
  unfold passRecorded
  dsimp only
  split
  · split <;> split <;> split <;> rfl
  · rfl

theorem passGate_eq (st : Stepping) (j : Nat) (ls : Bool) (t : Task) (ch : Bool) :
    passGate st j ls t ch =
      if (st.s.attests && merges t && ls && decide (t.«at» < Int64.ofNat t.line.length)) = true then
        if (!(mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).1) = true then
          (true, waitAttestation (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2 j)
        else if (((mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.getD j default).wait != "")
            = true then
          (false, { (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2 with
            s.tasks := putTask (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks j
              { (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2.s.tasks.getD j default with
                wait := "" } })
        else (false, (mergeAttested { st with s.tasks := putTask st.s.tasks j t } j).2)
      else if ch = true then (false, { st with s.tasks := putTask st.s.tasks j { t with wait := "" } })
      else (false, st) := by
  unfold passGate
  dsimp only
  -- Named, so that `rfl` does not try to reduce the gate's ancestry read on free tasks.
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j t } j = M
  rfl

theorem Keys.passAttested {a x : Stepping} {ti : Nat} (h : Keys a x) : OnP (Keys a) (passAttested x ti) := by
  show Keys a (Workflow.passAttested x ti).2
  rw [passAttested_eq, recordThen_eq, passGate_eq]
  have hk := passRecorded_key x ti
  generalize passRecorded x ti = p at hk ⊢
  obtain ⟨t, ch⟩ := p
  dsimp only at hk ⊢
  have hput : Keys a { x with s.tasks := putTask x.s.tasks ti t } := h.trans (KeysKept.put hk)
  have hM := Keys.mergeAttested (ti := ti) hput
  generalize Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks ti t } ti = M at hM ⊢
  obtain ⟨attested, M⟩ := M
  change Keys a M at hM
  split
  · split
    · exact Keys.waitAttestation hM
    · split
      · exact hM.trans (KeysKept.put rfl)
      · exact hM
  · split
    · exact h.trans (KeysKept.put hk)
    · exact h

theorem Keys.tellReviewerOnce {a x : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String} {prompt : Bool}
    {words : String → String → String} (h : Keys a x) : Keys a (tellReviewerOnce x t row other kind prompt words) := by
  frame_unfold [Workflow.tellReviewerOnce]
  repeat' frame_step

theorem Keys.tellClarification {a x : Stepping} {t : Task} {row : Row} {inputs : List String} (h : Keys a x) :
    Keys a (tellClarification x t row inputs) := by
  frame_unfold [Workflow.tellClarification]
  repeat' frame_step

theorem Keys.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} {by_ : String} (h : Keys a x) :
    Keys a (tellRejection x t row other by_) := by
  frame_unfold [Workflow.tellRejection]
  repeat' frame_step

/-! ### `NoRound`: what the exits that move no task do before they open the round -/

theorem NoRound.refl (a : Stepping) : NoRound a a := ⟨[], by rw [List.append_nil], by simp⟩

theorem NoRound.trans {a b c : Stepping} (h1 : NoRound a b) (h2 : NoRound b c) : NoRound a c := by
  obtain ⟨l1, e1, n1⟩ := h1
  obtain ⟨l2, e2, n2⟩ := h2
  exact ⟨l1 ++ l2, by rw [e2, e1, List.append_assoc], fun f hf => (List.mem_append.mp hf).elim (n1 f) (n2 f)⟩

theorem NoRound.emit {a x : Stepping} {f : Effect} (h : NoRound a x)
    (hf : f.kind ≠ EffectOpen ∨ f.«open».kind ≠ ObligationRound) : NoRound a (emit x f).2 :=
  h.trans ⟨[{ f with id := x.s.lastEffect + 1 }], rfl, by
    intro g hg
    rw [List.mem_singleton] at hg
    subst hg
    exact fun ⟨h1, h2⟩ => hf.elim (· h1) (· h2)⟩

theorem NoRound.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : NoRound a x)
    (he : E = x.effects) (_ : True) : NoRound a { s := S, effects := E, «at» := t } :=
  h.trans ⟨[], by rw [he, List.append_nil], by simp⟩

theorem NoRound.stuckRound {a x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : NoRound a x) :
    NoRound a (stuckRound x t row r by_) := by
  frame_unfold [Workflow.stuckRound]
  repeat' frame_step

theorem NoRound.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String}
    (h : NoRound a x) : NoRound a (tellStuckMergeState x t row r by_) := by
  frame_unfold [Workflow.tellStuckMergeState]
  repeat' frame_step

theorem NoRound.tellReviewerOnce {a x : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String} {prompt : Bool}
    {words : String → String → String} (h : NoRound a x) :
    NoRound a (tellReviewerOnce x t row other kind prompt words) := by
  cases prompt
  all_goals frame_unfold [Workflow.tellReviewerOnce, Bool.false_eq_true, eq_self_iff_true, ite_true, ite_false]
  all_goals repeat' frame_step

theorem NoRound.tellClarification {a x : Stepping} {t : Task} {row : Row} {inputs : List String}
    (h : NoRound a x) : NoRound a (tellClarification x t row inputs) := by
  frame_unfold [Workflow.tellClarification]
  repeat' frame_step

theorem NoRound.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} {by_ : String}
    (h : NoRound a x) : NoRound a (tellRejection x t row other by_) := by
  frame_unfold [Workflow.tellRejection]
  repeat' frame_step

theorem NoRound.rejectedAttestation {a x : Stepping} {t : Task} {row : Row} (h : NoRound a x) :
    OnP (NoRound a) (rejectedAttestation x t row) := by
  frame_unfold [Workflow.rejectedAttestation]
  repeat' frame_step

theorem NoRound.approveAttestation {a x : Stepping} {t : Task} {row : Row} (h : NoRound a x) :
    OnP (NoRound a) (approveAttestation x t row) := by
  frame_unfold [Workflow.approveAttestation]
  repeat' frame_step

/-- The task's round cleared at the reviewer's completion (`clearRound`, since c2101c3a beside the episode it answers)
emits nothing. -/
theorem NoRound.clearRound {a x : Stepping} {ti : Nat} (h : NoRound a x) : NoRound a (clearRound x ti).2 := by
  rw [clearRound_snd]
  split
  · exact h
  · exact h

/-- The end of the round obligation (`endRound`) emits a moot, no round effect. -/
theorem NoRound.endRound {a x : Stepping} {ti : Nat} (h : NoRound a x) : NoRound a (endRound x ti) := by
  frame_unfold [Workflow.endRound]
  repeat' frame_step

/-- The round `roundOpens` opens at the reviewer's completion, on a stepping that added no round obligation to `st`'s,
keeps the start limit. Restated for S3's Go c2101c3a (old form: `(hk : f.kind = EffectRound) : f.«open».workLimit =
""`): the round's obligation is the generic Open of kind `round` with the start limit (`roundEffect`). -/
theorem roundOpens_no_limit (st X : Stepping) (ti : Nat) (hX : NoRound st X) (f : Effect)
    (hf : f ∈ (roundOpens X ti byCompletion).effects.drop st.effects.length) (hk : f.kind = EffectOpen)
    (hr : f.«open».kind = ObligationRound) : f.«open».workLimit = Core.StartBound := by
  obtain ⟨l, hl, hn⟩ := hX
  unfold roundOpens at hf
  simp only [beq_self_eq_true, ↓reduceIte] at hf
  rw [openRound_effects] at hf
  split at hf
  · simp only [hl, List.append_assoc, List.drop_left, List.mem_append, List.mem_singleton] at hf
    rcases hf with hf | hf
    · exact absurd (show IsRoundOpen f from ⟨hk, hr⟩) (hn f hf)
    · subst hf
      rfl
  · simp only [hl, List.drop_left] at hf
    exact absurd (show IsRoundOpen f from ⟨hk, hr⟩) (hn f hf)

/-- G4's round obligation: at every exit of the reviewer's completion that moves no task, the round's own Open keeps
the start limit (`RoundNamesNoLimit`). -/
theorem settleRound_round_names_no_limit : RoundNamesNoLimit settleRound := by
  intro st ti row at_ c n w hm
  dsimp only
  rcases hm with ho | ho | ⟨ho, hrr, ha⟩ | ⟨ho, hon, hr⟩
  · rw [settleRound_open st ti row byCompletion at_ c n w ho]
    exact roundOpens_no_limit st st ti (NoRound.refl st)
  · by_cases hc : (reviewRound st.s (st.s.tasks.getD ti default) row at_).cause = .stuckMergeState
    · rw [settleRound_stuck_merge st ti row byCompletion at_ c n w ho hc]
      exact roundOpens_no_limit st _ ti (NoRound.tellStuckMergeState (NoRound.refl st))
    · rw [settleRound_stuck st ti row byCompletion at_ c n w ho hc]
      exact roundOpens_no_limit st _ ti (NoRound.stuckRound (NoRound.refl st))
  · rw [settleRound_unapproved st ti row byCompletion at_ c n w ho hrr ha]
    exact roundOpens_no_limit st _ ti (NoRound.approveAttestation (NoRound.refl st))
  · rw [settleRound_unreturned st ti row byCompletion at_ c n w ho hon hr]
    exact roundOpens_no_limit st _ ti (NoRound.tellRejection (NoRound.rejectedAttestation (NoRound.refl st)))

/-! ### The count of returns through an entry -/

/-- `b` is `a` but at index `k`, where the task keeps its id. -/
def Only (k : Nat) (a b : List Task) : Prop :=
  b.length = a.length ∧ (∀ j, j ≠ k → b.getD j default = a.getD j default) ∧
    (b.getD k default).id = (a.getD k default).id

theorem Only.refl (k : Nat) (a : List Task) : Only k a a := ⟨rfl, fun _ _ => rfl, rfl⟩

theorem Only.of_eq {k : Nat} {a b : List Task} (h : b = a) : Only k a b := h ▸ Only.refl k a

theorem Only.trans {k : Nat} {a b c : List Task} (h1 : Only k a b) (h2 : Only k b c) : Only k a c :=
  ⟨h2.1.trans h1.1, fun j hj => (h2.2.1 j hj).trans (h1.2.1 j hj), h2.2.2.trans h1.2.2⟩

theorem Only.ite {k : Nat} {a b d : List Task} {c : Prop} [Decidable c] (h1 : Only k a b) (h2 : Only k a d) :
    Only k a (if c then b else d) := by
  split
  · exact h1
  · exact h2

theorem Only.put {k : Nat} {a : List Task} {u : Task} (h : u.id = (a.getD k default).id) :
    Only k a (putTask a k u) := by
  unfold putTask
  refine ⟨List.length_set, fun j hj => ?_, ?_⟩
  · simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj)]
  · by_cases hk : k < a.length
    · simp [List.getD_eq_getElem?_getD, hk] at h ⊢
      exact h
    · rw [List.set_eq_of_length_le (by omega)]

theorem Only.ids {k : Nat} {a b : List Task} (h : Only k a b) : b.map (·.id) = a.map (·.id) := by
  apply List.ext_getElem (by simp [h.1])
  intro n h1 h2
  simp only [List.getElem_map]
  have hn : n < a.length := by simpa using h2
  have hn' : n < b.length := by simpa using h1
  by_cases hk : n = k
  · subst hk
    have := h.2.2
    simpa [List.getD_eq_getElem?_getD, hn, hn'] using this
  · have := h.2.1 n hk
    simp [List.getD_eq_getElem?_getD, hn, hn'] at this
    rw [this]

theorem Only.taskIndex {k : Nat} {a b : List Task} (h : Only k a b) (id : String) :
    Workflow.taskIndex b id = Workflow.taskIndex a id :=
  taskIndex_of_ids id h.ids

theorem holdsStart_only (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hid : (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).id = t.id) :
    Only (taskIndex st.s.tasks t.id).1 st.s.tasks (holdsStart st t mb c reason ended).2.s.tasks := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · obtain ⟨u, hu, h⟩ := holdRetro_tasks st (taskIndex st.s.tasks t.id).1 t _ ended
    rw [h]
    exact Only.put ((congrArg Prod.fst hu).trans hid.symm)
  · split
    · obtain ⟨u, hu, h⟩ := awaitChildren_tasks st (taskIndex st.s.tasks t.id).1 t mb c reason ended
      rw [h]
      exact Only.put ((congrArg Prod.fst hu).trans hid.symm)
    · split
      · exact Only.put hid.symm
      · exact Only.refl _ _

theorem enterReady_only (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput)
    (hid : (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).id = t.id) :
    Only (taskIndex st.s.tasks t.id).1 st.s.tasks
      (enterReady st t step claim mb c reason ended fromAgent failed).s.tasks := by
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, ite_s_tasks, ite_id_s_tasks, ite_self, emit_tasks,
    tellEnded_tasks, owe_tasks, rememberRunningAgent_tasks, mootOwed_tasks, mootAgentTask_tasks, takeMerge_tasks]
  repeat' (first | apply Only.ite | exact Only.refl _ _ | exact Only.put hid.symm)

/-- `enter` writes at most the task at its id's index, where it keeps the id. -/
theorem enter_only (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hid : (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).id = t.id) :
    Only (taskIndex st.s.tasks t.id).1 st.s.tasks (enter st t mb c reason ended).s.tasks := by
  have h1 := holdsStart_only (forgetRunningAgent st t.id) t mb c reason ended
    (by rw [forgetRunningAgent_tasks]; exact hid)
  rw [forgetRunningAgent_tasks] at h1
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c reason ended = p at h1 ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at h1 ⊢
  have hi : taskIndex st2.s.tasks t.id = taskIndex st.s.tasks t.id := h1.taskIndex t.id
  have hself := taskIndex_getD_self st2.s.tasks t.id
  rw [hi] at hself
  rw [hi]
  split
  · rw [rememberHeldRetroAgent_tasks]; exact h1
  · apply h1.trans
    split
    · apply Only.of_eq
      simp only [tellEnded_tasks]
    · split
      · split
        all_goals
          simp only [tellEnded_tasks, waitAgent_tasks, mootOwed_tasks]
          rw [hself]
          exact Only.put rfl
      · have := enterReady_only st2 (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)
          (stepAt (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)
            (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).«at»).1
          (claimOf st2.s (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)
            (st2.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).«at»)
          mb c reason ended false default (by rw [hself])
        rw [hself] at this
        rw [afterEntry_tasks]; exact this

/-- Entering `t`, the task at `ti`, keeps the count of returns at `ti`. -/
theorem enter_pass_at (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (ti : Nat) (hti : ti < st.s.tasks.length) (hget : st.s.tasks.getD ti default = t) :
    ((enter st t mb c reason ended).s.tasks.getD ti default).pass = t.pass := by
  have hmem : t.id ∈ st.s.tasks.map (·.id) := by
    rw [← hget]
    exact List.mem_map_of_mem (getD_mem hti)
  obtain ⟨-, hkid⟩ := taskIndex_mem hmem
  by_cases hki : (taskIndex st.s.tasks t.id).1 = ti
  · have hf := enter_frame st t mb c reason ended (by rw [hki, hget])
    have := hf.key_eq ti
    rw [hget] at this
    exact congrArg (fun x => x.2.2.1) this
  · have ho := enter_only st t mb c reason ended hkid
    rw [ho.2.1 ti (Ne.symm hki), hget]

/-- A step that passes keeps the count of returns of its task. -/
theorem moveOn_pass (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hti : ti < st.s.tasks.length) :
    ((moveOn st ti c n w).s.tasks.getD ti default).pass = (st.s.tasks.getD ti default).pass := by
  have hK : Keys st (passAttested st ti).2 := Keys.passAttested (Keys.refl st)
  unfold moveOn moveOnWithApproval
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, bne_self_eq_false, Bool.false_eq_true, ↓reduceIte]
  generalize passAttested st ti = q at hK ⊢
  obtain ⟨held, st1⟩ := q
  dsimp only at hK ⊢
  have hpass : (st1.s.tasks.getD ti default).pass = (st.s.tasks.getD ti default).pass :=
    congrArg (fun x => x.2.2.1) (hK.2 ti)
  have hlen : ti < st1.s.tasks.length := hK.1 ▸ hti
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    split
    · simp only [emit_tasks, tellEnded_tasks, forgetRunningAgent_tasks, mootOwed_tasks]
      rw [putTask_getD_same hlen]
      exact hpass
    · simp only [emit_tasks, mootOwed_tasks]
      rw [enter_pass_at _ _ _ _ _ _ ti (by simpa [putTask] using hlen) (putTask_getD_same hlen)]
      exact hpass
  · simp only [↓reduceIte]
    split <;> exact hpass

/-- G5 (INFRA-3570 R7: "A task whose work is already on main does not return ... its step passes"; R27, "Work on main";
N4, which LEGION confirmed at 2026-12-18 07:39Z, with the order of 15:32Z): a request for changes on a task whose work is
on main sends it back nowhere: its count of returns does not grow and no run of it ends failed. At the reviewer's
completion, at a review step that runs again at the merge the run passes (`rerunPassed`, which ends it passed);
elsewhere the task moves on; at any other fact the reviewer is told and nothing moves (8594292a). Restated from the
brief with `w.result ≠ ResultFailed`: the settle ends the run with the record its caller hands it (`moveOn` keeps a
named result), and every caller hands one with no result (`endingOf`); a caller that names `failed` ends that run
failed itself. -/
theorem settleRound_keeps_merged_work : SettleKeepsMergedWork settleRound := by
  intro st ti row by_ at_ c n w
  dsimp only
  intro hti hr hon hw
  rw [settleRound_onMain st ti row by_ at_ c n w hr hon]
  dsimp only
  have hK : Keys st (tellRejection st (st.s.tasks.getD ti default) row
      (reviewRound st.s (st.s.tasks.getD ti default) row at_).other by_) := Keys.tellRejection (Keys.refl st)
  have hA := Adds.tellRejection (t := st.s.tasks.getD ti default) (row := row)
    (other := (reviewRound st.s (st.s.tasks.getD ti default) row at_).other) (by_ := by_) (Adds.refl st)
  have hdrop : ∀ x : Stepping, Adds st x → ∀ f ∈ x.effects.drop st.effects.length,
      ¬ (f.kind = EffectEndStep ∧ f.step.result = ResultFailed) := by
    intro x hx f hf
    obtain ⟨l, hl, hn⟩ := hx
    rw [hl, List.drop_left] at hf
    exact hn f hf
  split
  · exact ⟨congrArg (fun x => x.2.2.1) (hK.2 ti), hdrop _ hA⟩
  split
  · refine ⟨?_, hdrop _ (Adds.rerunPassed hA)⟩
    rw [rerunPassed_pass _ ti _ w (hK.1 ▸ hti)]
    exact congrArg (fun x => x.2.2.1) (hK.2 ti)
  · refine ⟨?_, hdrop _ (Adds.moveOn (ti := ti) (c := c) (n := n) hw hA)⟩
    rw [moveOn_pass _ ti c n w (hK.1 ▸ hti)]
    exact congrArg (fun x => x.2.2.1) (hK.2 ti)

/-- info: 'Workflow.Round.reviewOn_comment' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reviewOn_comment
/-- info: 'Workflow.Round.reviewOn_earlier' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reviewOn_earlier
/-- info: 'Workflow.Round.roundEvent_earlier' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms roundEvent_earlier
/-- info: 'Workflow.Round.step_earlier_run_decides_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_earlier_run_decides_nothing
/-- info: 'Workflow.Round.hold_ne_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms hold_ne_merge
/-- info: 'Workflow.Round.tellMerger_told' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tellMerger_told
/-- info: 'Workflow.Round.tellMerger_merges_only_on_yes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tellMerger_merges_only_on_yes
/-- info: 'Workflow.Round.mootOwed_pr' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms mootOwed_pr
/-- info: 'Workflow.Round.mootAgentTask_pr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mootAgentTask_pr
/-- info: 'Workflow.Round.tellEnded_pr' does not depend on any axioms -/
#guard_msgs in #print axioms tellEnded_pr
/-- info: 'Workflow.Round.rememberRunningAgent_pr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rememberRunningAgent_pr
/-- info: 'Workflow.Round.waitAgent_pr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitAgent_pr
/-- info: 'Workflow.Round.takeMerge_pr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms takeMerge_pr
/-- info: 'Workflow.Round.ite_s_pr' does not depend on any axioms -/
#guard_msgs in #print axioms ite_s_pr
/-- info: 'Workflow.Round.ite_id_s_pr' does not depend on any axioms -/
#guard_msgs in #print axioms ite_id_s_pr
/-- info: 'Workflow.Round.emit_pr' does not depend on any axioms -/
#guard_msgs in #print axioms emit_pr
/-- info: 'Workflow.Round.owe_pr' depends on axioms: [propext] -/
#guard_msgs in #print axioms owe_pr
/-- info: 'Workflow.Round.enterReady_pr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterReady_pr
/-- info: 'Workflow.Round.holdRerun_pr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms holdRerun_pr
/-- info: 'Workflow.Round.rerunStart_pr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerunStart_pr
/-- info: 'Workflow.Round.oweRerun_pr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms oweRerun_pr
/-- info: 'Workflow.Round.tellMerger_approval' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tellMerger_approval
/-- info: 'Workflow.Round.resetApproval_reads_no' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms resetApproval_reads_no
/-- info: 'Workflow.Round.resetOn_reads_no' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms resetOn_reads_no
/-- info: 'Workflow.Round.resetOn_none' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms resetOn_none
/-- info: 'Workflow.Round.resetBy_change_head' depends on axioms: [propext] -/
#guard_msgs in #print axioms resetBy_change_head
/-- info: 'Workflow.Round.changeOn_own' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms changeOn_own
/-- info: 'Workflow.Round.changeOn_reset_reads_no' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms changeOn_reset_reads_no
/-- info: 'Workflow.Round.changeOn_no_reset_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms changeOn_no_reset_keeps
/-- info: 'Workflow.Round.put_shape' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms put_shape
/-- info: 'Workflow.Round.find_shape' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms find_shape
/-- info: 'Workflow.Round.rowAt_putRow' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rowAt_putRow
/-- info: 'Workflow.Round.withoutDeferred_key' does not depend on any axioms -/
#guard_msgs in #print axioms withoutDeferred_key
/-- info: 'Workflow.Round.withoutDeferred_stuck' does not depend on any axioms -/
#guard_msgs in #print axioms withoutDeferred_stuck
/-- info: 'Workflow.Round.stuckRound_effects' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stuckRound_effects
/-- info: 'Workflow.Round.settleRound_stuck' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_stuck
/-- info: 'Workflow.Round.openRound_effects' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms openRound_effects
/-- info: 'Workflow.Round.roundOpens_new' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms roundOpens_new
/-- info: 'Workflow.Round.settleRound_tells_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_tells_once
/-- info: 'Workflow.Round.tellMerger_grows' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tellMerger_grows
/-- info: 'Workflow.Round.exists_tellMerger' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms exists_tellMerger
/-- info: 'Workflow.Round.waitAgent_owes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waitAgent_owes
/-- info: 'Workflow.Round.enterReady_owes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterReady_owes
/-- info: 'Workflow.Round.rerunStart_owes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerunStart_owes
/-- info: 'Workflow.Round.oweRerun_owes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms oweRerun_owes
/-- info: 'Workflow.Round.oweRerun_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms oweRerun_put
/-- info: 'Workflow.Round.bindMergePull_getD' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms bindMergePull_getD
/-- info: 'Workflow.Round.bindMergePull_length' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms bindMergePull_length
/-- info: 'Workflow.Round.resetApproval_owes_rerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms resetApproval_owes_rerun
/-- info: 'Workflow.Round.settleRound_open' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_open
/-- info: 'Workflow.Round.settleRound_open_emits_round' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_open_emits_round
/-- info: 'Workflow.Round.settleRound_open_waits_asks_none' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_open_waits_asks_none
/-- info: 'Workflow.Round.settleRound_stuck_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_stuck_merge
/-- info: 'Workflow.Round.settleRound_unapproved' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_unapproved
/-- info: 'Workflow.Round.settleRound_unreturned' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_unreturned
/-- info: 'Workflow.Round.settleRound_onMain' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_onMain
/-- info: 'Workflow.Round.on_ite' does not depend on any axioms -/
#guard_msgs in #print axioms on_ite
/-- info: 'Workflow.Round.on_bind' does not depend on any axioms -/
#guard_msgs in #print axioms on_bind
/-- info: 'Workflow.Round.onP_bind' does not depend on any axioms -/
#guard_msgs in #print axioms onP_bind
/-- info: 'Workflow.Round.on_pure' does not depend on any axioms -/
#guard_msgs in #print axioms on_pure
/-- info: 'Workflow.Round.on_run' does not depend on any axioms -/
#guard_msgs in #print axioms on_run
/-- info: 'Workflow.Round.onP_run' does not depend on any axioms -/
#guard_msgs in #print axioms onP_run
/-- info: 'Workflow.Round.onP_pure' does not depend on any axioms -/
#guard_msgs in #print axioms onP_pure
/-- info: 'Workflow.Round.onP_mk' does not depend on any axioms -/
#guard_msgs in #print axioms onP_mk
/-- info: 'Workflow.Round.onP_ite' does not depend on any axioms -/
#guard_msgs in #print axioms onP_ite
/-- info: 'Workflow.Round.on_forIn' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms on_forIn
/-- info: 'Workflow.Round.on_forIn_range' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms on_forIn_range
/-- info: 'Workflow.Round.on_forIn_fst' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms on_forIn_fst
/-- info: 'Workflow.Round.on_bind_fst' does not depend on any axioms -/
#guard_msgs in #print axioms on_bind_fst
/-- info: 'Workflow.Round.on_bind_data' does not depend on any axioms -/
#guard_msgs in #print axioms on_bind_data
/-- info: 'Workflow.Round.onP_bind_data' does not depend on any axioms -/
#guard_msgs in #print axioms onP_bind_data
/-- info: 'Workflow.Round.onStep_bind_data' does not depend on any axioms -/
#guard_msgs in #print axioms onStep_bind_data
/-- info: 'Workflow.Round.onStepM_yield' does not depend on any axioms -/
#guard_msgs in #print axioms onStepM_yield
/-- info: 'Workflow.Round.onStepM_done' does not depend on any axioms -/
#guard_msgs in #print axioms onStepM_done
/-- info: 'Workflow.Round.onStepM_yield_var' does not depend on any axioms -/
#guard_msgs in #print axioms onStepM_yield_var
/-- info: 'Workflow.Round.onStepM_done_var' does not depend on any axioms -/
#guard_msgs in #print axioms onStepM_done_var
/-- info: 'Workflow.Round.onStep_bind' does not depend on any axioms -/
#guard_msgs in #print axioms onStep_bind
/-- info: 'Workflow.Round.onStep_yield' does not depend on any axioms -/
#guard_msgs in #print axioms onStep_yield
/-- info: 'Workflow.Round.onStep_done' does not depend on any axioms -/
#guard_msgs in #print axioms onStep_done
/-- info: 'Workflow.Round.onStep_ite' does not depend on any axioms -/
#guard_msgs in #print axioms onStep_ite
/-- info: 'Workflow.Round.optOn_forIn' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms optOn_forIn
/-- info: 'Workflow.Round.onP_bind_early' does not depend on any axioms -/
#guard_msgs in #print axioms onP_bind_early
/-- info: 'Workflow.Round.optOnStep_done' does not depend on any axioms -/
#guard_msgs in #print axioms optOnStep_done
/-- info: 'Workflow.Round.optOnStep_yield_none' does not depend on any axioms -/
#guard_msgs in #print axioms optOnStep_yield_none
/-- info: 'Workflow.Round.optOnStep_yield_same' does not depend on any axioms -/
#guard_msgs in #print axioms optOnStep_yield_same
/-- info: 'Workflow.Round.optOn_some' does not depend on any axioms -/
#guard_msgs in #print axioms optOn_some
/-- info: 'Workflow.Round.optOn_none' does not depend on any axioms -/
#guard_msgs in #print axioms optOn_none
/-- info: 'Workflow.Round.ite_app' does not depend on any axioms -/
#guard_msgs in #print axioms ite_app
/-- info: 'Workflow.Round.ite_app2' does not depend on any axioms -/
#guard_msgs in #print axioms ite_app2
/-- info: 'Workflow.Round.not_failed_of_kind' does not depend on any axioms -/
#guard_msgs in #print axioms not_failed_of_kind
/-- info: 'Workflow.Round.not_failed_of_result' does not depend on any axioms -/
#guard_msgs in #print axioms not_failed_of_result
/-- info: 'Workflow.Round.KeysKept.refl' depends on axioms: [propext] -/
#guard_msgs in #print axioms KeysKept.refl
/-- info: 'Workflow.Round.KeysKept.trans' depends on axioms: [propext] -/
#guard_msgs in #print axioms KeysKept.trans
/-- info: 'Workflow.Round.KeysKept.put' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms KeysKept.put
/-- info: 'Workflow.Round.Adds.refl' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Adds.refl
/-- info: 'Workflow.Round.Adds.trans' depends on axioms: [propext] -/
#guard_msgs in #print axioms Adds.trans
/-- info: 'Workflow.Round.Adds.of_effects' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Adds.of_effects
/-- info: 'Workflow.Round.Adds.emit' depends on axioms: [propext] -/
#guard_msgs in #print axioms Adds.emit
/-- info: 'Workflow.Round.Adds.mk' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Adds.mk
/-- info: 'Workflow.Round.Adds.mootOwed' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Adds.mootOwed
/-- info: 'Workflow.Round.Adds.mootAgentTask' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.mootAgentTask
/-- info: 'Workflow.Round.Adds.forgetRunningAgent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.forgetRunningAgent
/-- info: 'Workflow.Round.Adds.rememberRunningAgent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.rememberRunningAgent
/-- info: 'Workflow.Round.Adds.rememberHeldRetroAgent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.rememberHeldRetroAgent
/-- info: 'Workflow.Round.Adds.tellEnded' depends on axioms: [propext] -/
#guard_msgs in #print axioms Adds.tellEnded
/-- info: 'Workflow.Round.Adds.owe' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Adds.owe
/-- info: 'Workflow.Round.Adds.holdRetro' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.holdRetro
/-- info: 'Workflow.Round.Adds.awaitChildren' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.awaitChildren
/-- info: 'Workflow.Round.Adds.holdsStart' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.holdsStart
/-- info: 'Workflow.Round.Adds.waitAgent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.waitAgent
/-- info: 'Workflow.Round.Adds.takeMerge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.takeMerge
/-- info: 'Workflow.Round.Adds.enterReady' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.enterReady
/-- info: 'Workflow.Round.Adds.tellMerger' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.tellMerger
/-- info: 'Workflow.Round.Adds.holdRerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.holdRerun
/-- info: 'Workflow.Round.Adds.rerunStart' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.rerunStart
/-- info: 'Workflow.Round.Adds.oweRerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.oweRerun
/-- info: 'Workflow.Round.Adds.afterEntry' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.afterEntry
/-- info: 'Workflow.Round.Adds.enter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.enter
/-- info: 'Workflow.Round.Adds.waitAttestation' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.waitAttestation
/-- info: 'Workflow.Round.Adds.tellInputHead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.tellInputHead
/-- info: 'Workflow.Round.Adds.queueAttestationRead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.queueAttestationRead
/-- info: 'Workflow.Round.Adds.finishPass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.finishPass
/-- info: 'Workflow.Round.Adds.finishRounds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.finishRounds
/-- info: 'Workflow.Round.Adds.finishAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.finishAttested
/-- info: 'Workflow.Round.Adds.mergeAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.mergeAttested
/-- info: 'Workflow.Round.Adds.passAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.passAttested
/-- info: 'Workflow.Round.Adds.moveOn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.moveOn
/-- info: 'Workflow.Round.Adds.tellReviewerOnce' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.tellReviewerOnce
/-- info: 'Workflow.Round.Adds.tellRejection' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.tellRejection
/-- info: 'Workflow.Round.Keys.refl' depends on axioms: [propext] -/
#guard_msgs in #print axioms Keys.refl
/-- info: 'Workflow.Round.Keys.emit' depends on axioms: [propext] -/
#guard_msgs in #print axioms Keys.emit
/-- info: 'Workflow.Round.Keys.mk' depends on axioms: [propext] -/
#guard_msgs in #print axioms Keys.mk
/-- info: 'Workflow.Round.Keys.mootOwed' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Keys.mootOwed
/-- info: 'Workflow.Round.Keys.forgetRunningAgent' depends on axioms: [propext] -/
#guard_msgs in #print axioms Keys.forgetRunningAgent
/-- info: 'Workflow.Round.Keys.waitAttestation' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Keys.waitAttestation
/-- info: 'Workflow.Round.Keys.tellInputHead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Keys.tellInputHead
/-- info: 'Workflow.Round.Keys.queueAttestationRead' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Keys.queueAttestationRead
/-- info: 'Workflow.Round.Keys.finishPass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Keys.finishPass
/-- info: 'Workflow.Round.Keys.finishRounds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Keys.finishRounds
/-- info: 'Workflow.Round.Keys.finishAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Keys.finishAttested
/-- info: 'Workflow.Round.Keys.mergeAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Keys.mergeAttested
/-- info: 'Workflow.Round.Keys.trans' depends on axioms: [propext] -/
#guard_msgs in #print axioms Keys.trans
/-- info: 'Workflow.Round.recordThen_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms recordThen_eq
/-- info: 'Workflow.Round.passAttested_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passAttested_eq
/-- info: 'Workflow.Round.passRecorded_key' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passRecorded_key
/-- info: 'Workflow.Round.passGate_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passGate_eq
/-- info: 'Workflow.Round.Keys.passAttested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Keys.passAttested
/-- info: 'Workflow.Round.Keys.tellReviewerOnce' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Keys.tellReviewerOnce
/-- info: 'Workflow.Round.Keys.tellRejection' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Keys.tellRejection
/-- info: 'Workflow.Round.NoRound.refl' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms NoRound.refl
/-- info: 'Workflow.Round.NoRound.trans' depends on axioms: [propext] -/
#guard_msgs in #print axioms NoRound.trans
/-- info: 'Workflow.Round.NoRound.emit' depends on axioms: [propext] -/
#guard_msgs in #print axioms NoRound.emit
/-- info: 'Workflow.Round.NoRound.mk' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms NoRound.mk
/-- info: 'Workflow.Round.NoRound.stuckRound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoRound.stuckRound
/-- info: 'Workflow.Round.NoRound.tellStuckMergeState' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoRound.tellStuckMergeState
/-- info: 'Workflow.Round.NoRound.tellReviewerOnce' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoRound.tellReviewerOnce
/-- info: 'Workflow.Round.NoRound.tellRejection' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoRound.tellRejection
/-- info: 'Workflow.Round.NoRound.rejectedAttestation' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoRound.rejectedAttestation
/-- info: 'Workflow.Round.NoRound.approveAttestation' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoRound.approveAttestation
/-- info: 'Workflow.Round.NoRound.clearRound' depends on axioms: [propext] -/
#guard_msgs in #print axioms NoRound.clearRound
/-- info: 'Workflow.Round.NoRound.endRound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms NoRound.endRound
/-- info: 'Workflow.Round.roundOpens_no_limit' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms roundOpens_no_limit
/-- info: 'Workflow.Round.settleRound_round_names_no_limit' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_round_names_no_limit
/-- info: 'Workflow.Round.Only.refl' depends on axioms: [propext] -/
#guard_msgs in #print axioms Only.refl
/-- info: 'Workflow.Round.Only.of_eq' depends on axioms: [propext] -/
#guard_msgs in #print axioms Only.of_eq
/-- info: 'Workflow.Round.Only.trans' depends on axioms: [propext] -/
#guard_msgs in #print axioms Only.trans
/-- info: 'Workflow.Round.Only.ite' depends on axioms: [propext] -/
#guard_msgs in #print axioms Only.ite
/-- info: 'Workflow.Round.Only.put' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Only.put
/-- info: 'Workflow.Round.Only.ids' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Only.ids
/-- info: 'Workflow.Round.Only.taskIndex' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms Only.taskIndex
/-- info: 'Workflow.Round.holdsStart_only' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms holdsStart_only
/-- info: 'Workflow.Round.enterReady_only' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enterReady_only
/-- info: 'Workflow.Round.enter_only' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enter_only
/-- info: 'Workflow.Round.enter_pass_at' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms enter_pass_at
/-- info: 'Workflow.Round.moveOn_pass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moveOn_pass
/-- info: 'Workflow.Round.Adds.rerunPassed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Adds.rerunPassed
/-- info: 'Workflow.Round.rerunPassed_pass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerunPassed_pass
/-- info: 'Workflow.Round.settleRound_keeps_merged_work' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_keeps_merged_work

end Workflow.Round
