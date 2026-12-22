import Cores.Workflow.Rows.Fixtures

/-!
# The issue the review round's witnesses run on

Issue `LEG-7` (`Rows/Fixtures.lean`) with one task `a` on a line of three steps: implement (place 1), review (place 2,
role `reviewer`, type review) and merge (place 3, role `merger`). Its own pull request is `acme/app#7`, open at head
`h2`. The planted faults of `Faults/Round*.lean` and their controls read these states.
-/

namespace Workflow.Witnesses.Round

open Workflow Workflow.Rows.Fixtures

def reviewer : LineStep := lineStep Reviewing Reviewer false false TypeReview
def merger : LineStep := lineStep Merging Merger false false ""

/-- Implement (1), review (2), merge (3). -/
def line : List LineStep := [implementer, reviewer, merger]

/-- The reviewer's claim. -/
def reviewerClaim : String := "LEG-7/" ++ Reviewer

/-- Task `a`'s own pull request, open at `head`, GitHub's merge state of it `mergeState`. -/
def pull (head mergeState : String) : PullRequest :=
  { (default : PullRequest) with task := "a", state := PullRequestOpen, head, repo := "acme/app", number := 7, mergeState }

/-- Task `a` at `place`, the implementer's run of entry 1 and the reviewer's of entry `entry`, its own pull request
open at `h2` with GitHub's merge state `mergeState`. -/
def at_ (place entry : Int64) (mergeState : String) : State :=
  { issue [task "a" line place] [run "a" 1 Implementer 1, run "a" 2 Reviewer entry] with
    pullRequest := pull "h2" mergeState }

/-- The reviewer's row at place 2, completed at `h2`, with `decision`. -/
def reviewRow (decision : ReviewDecision) : Row :=
  { (default : Row) with task := "a", place := 2, role := Reviewer, claim := reviewerClaim, commit := "h2",
                         record := "rec", decision }

/-- `s` with the reviewer's row holding `decision`. -/
def withRow (s : State) (decision : ReviewDecision) : State := { s with rows := [reviewRow decision] }

/-- A review of `acme/app#7` at `h2` of `state`, by the review App for the reviewer's claim and `entry`. -/
def appReview (state : String) (entry : Int64) : Review :=
  { (default : Review) with repo := "acme/app", number := 7, id := 11, state, head := "h2", byApp := true,
                            claim := reviewerClaim, entry, submitted := 100 }

/-- The review event of `rv` on task `a`'s own pull request, at `h2`, GitHub's merge state `mergeState`. -/
def reviewEvent (rv : Review) (mergeState : String) : Event :=
  NewPullRequest 300 { task := "a", pullRequest := pull "h2" mergeState, tells := false,
                       cause := CauseReview, review := rv }

/-- Task `a` at its merge, its own pull request open at `h2` on `main` with the approval `approval` (INFRA-3570 spec
v117, R13). -/
def atMerge (approval : Approval) : State :=
  { at_ 3 1 MergeStateClean with
    pullRequest := { pull "h2" MergeStateClean with approval, base := "main" } }

/-- The approval of task `a`'s own pull request, reading `yes`. -/
def approval (yes : Bool) : Approval := { yes }

/-- The stepping of `s` at time 300 with no effects. -/
def stepping (s : State) : Stepping := { s, effects := [], «at» := 300 }

/-- Task `a` at its review, its own pull request merged to main (`onMain`). -/
def mergedAtReview (decision : ReviewDecision) : State :=
  let s := withRow (at_ 2 1 MergeStateClean) decision
  { s with tasks := [{ task "a" line 2 with pullState := PullRequestMerged }] }

/-- No GitHub review can even settle a round that already has a completion. -/
def GitHubReviewInert (next : State → Event → State × List Effect) : Prop :=
  ∀ s e, e.kind = EventPullRequest → e.pullRequest.cause = CauseReview → next s e = (s, [])

theorem github_review_inert : GitHubReviewInert step := by
  intro s e hk hc
  simp [step, hk, pullRequestStep, roundEvent, hc, CauseReview, EventPullRequest, EventReport, EventDelivered,
    Id.run, pure]

/-- Plant dispatches the event to the former GitHub decision writer instead of ignoring it. -/
def githubWrites (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventPullRequest && e.pullRequest.cause == CauseReview then
    let st := reviewOn { s, effects := [], «at» := e.«at» } 0 e.pullRequest.review
    (st.s, st.effects)
  else step s e

theorem github_approval_refuted : ¬ GitHubReviewInert githubWrites := by
  intro h
  let s := at_ 2 1 MergeStateClean
  let e := reviewEvent (appReview DecisionApproved 1) MergeStateClean
  have he := h s e rfl rfl
  have hn : githubWrites s e ≠ (s, []) := by decide +kernel
  exact hn he

theorem github_dismissal_refuted : ¬ GitHubReviewInert githubWrites := by
  intro h
  let s := atMerge (approval true)
  let e := reviewEvent (appReview "dismissed" 1) MergeStateClean
  have he := h s e rfl rfl
  have hn : githubWrites s e ≠ (s, []) := by decide +kernel
  exact hn he

theorem github_changes_refuted : ¬ GitHubReviewInert githubWrites := by
  intro h
  let s := atMerge (approval true)
  let e := reviewEvent (appReview DecisionChangesRequested 1) MergeStateClean
  have he := h s e rfl rfl
  have hn : githubWrites s e ≠ (s, []) := by decide +kernel
  exact hn he

def completion (verdict : String) : Report :=
  { reportOf "reviewer-report" Reviewer "a" 1 verdict "reviewed" with
    body := "review report", record := "record-review", version := 1 }

theorem approval_from_completion :
    let out := step (at_ 2 1 MergeStateClean) (NewReport 200 (completion VerdictPass))
    let row := rowAt out.1.rows "a" 2 Reviewer
    (row.decision.state, row.decision.head, row.decision.body, row.decision.entry) =
      (DecisionApproved, "h2", "review report", 1) ∧
    out.1.pullRequest.approval.yes = true ∧ (out.1.tasks.getD 0 default).«at» = 3 := by
  decide +kernel

theorem changes_from_completion :
    let out := step (at_ 2 1 MergeStateClean) (NewReport 200 { completion VerdictFail with returnTo := 1 })
    (rowAt out.1.rows "a" 2 Reviewer).decision.state = DecisionChangesRequested ∧
    out.1.pullRequest.approval.yes = false ∧ (out.1.tasks.getD 0 default).«at» = 1 := by
  decide +kernel

theorem refusing_incomplete_decisions :
    let s := at_ 2 1 MergeStateClean
    let r := completion VerdictPass
    let refusal (r : Report) := (step s (NewReport 200 r)).2.map (·.refuse.code)
    refusal { r with commit := "" } = ["VERDICT_COMMIT_REQUIRED"] ∧
    refusal { r with verdict := "" } = ["REVIEWER_VERDICT_REQUIRED"] ∧
    refusal { r with commit := "h1" } = ["REVIEW_HEAD_MOVED"] := by
  decide +kernel

theorem conflict_waits_for_merge_state :
    let s := at_ 2 1 ""
    let pr := { s.pullRequest with conflictingHead := "h2" }
    let out := step { s with pullRequest := pr } (NewReport 200 (completion VerdictPass))
    let row := rowAt out.1.rows "a" 2 Reviewer
    row.decision.state = DecisionApproved ∧ deferredFor row out.1.pullRequest = true ∧
    (out.1.tasks.getD 0 default).«at» = 2 ∧ out.2.any (·.kind == EffectReadMergeState) = true := by
  decide +kernel

theorem current_review_approval_fields (old : ReviewDecision) (entry : Run) (r : Report)
    (h : r.verdict = VerdictPass) :
    let d := reviewDecision old entry r
    (d.state, d.head, d.body, d.entry, d.person, d.review) =
      (DecisionApproved, r.commit, r.body, entry.entry, false, 0) := by
  simp [reviewDecision, takenBack, h, VerdictPass, VerdictFail] <;> exact ⟨rfl, rfl⟩

theorem current_review_changes_fields (old : ReviewDecision) (entry : Run) (r : Report)
    (h : r.verdict = VerdictFail) :
    let d := reviewDecision old entry r
    (d.state, d.head, d.body, d.entry, d.person, d.review) =
      (DecisionChangesRequested, r.commit, r.body, entry.entry, false, 0) := by
  simp [reviewDecision, takenBack, h] <;> exact ⟨rfl, rfl⟩

theorem deferred_approval_does_not_pass (now : Core.Time) (row : Row) (pr : PullRequest)
    (hd : completionDecided row row.decision = true) (hv : row.verdict = VerdictPass)
    (hs : row.decision.state = DecisionApproved) (ha : approvalStands pr true row.decision.head = true)
    (hp : pr.state = PullRequestOpen) (hwait : deferredFor row pr = true) :
    pullRound now row row.decision (some pr) true = default := by
  simp [pullRound, hd, hs, ha, hp, hwait, DecisionApproved, DecisionChangesRequested, PullRequestOpen,
    PullRequestClosed, PullRequestMerged, Id.run, pure]

/-- A GitHub vote is not completion evidence for forward recovery.
The loaded Go control is `TestALegacyMergeCarriesOnlyAnApprovalOfThePreMoveHead`. -/
def priorReview (verdict : String) : Row :=
  { reviewRow { (default : ReviewDecision) with state := DecisionApproved, head := "h2", entry := 1 } with
    completed := 200, verdict }

def priorState (verdict : String) : State :=
  { atMerge default with rows := [priorReview verdict] }

def forwardHead : Event :=
  NewPullRequest 300 { task := "a", tells := false, cause := "synchronize", pullRequest := pull "h3" MergeStateClean }

theorem forward_restores_completed_approval :
    (step (priorState VerdictPass) forwardHead).1.pullRequest.approval = { yes := true, head := "h2" } := by
  decide +kernel

theorem forward_without_completion_owes_review :
    let out := step (priorState "") forwardHead
    out.1.pullRequest.approval.yes = false ∧ (out.1.tasks.getD 0 default).reruns = [2] := by
  decide +kernel

/-- Plant restores approval from the old head even though no completed review approved it. -/
def recoverWithoutCompletion (s : State) (e : Event) : State × List Effect :=
  let out := step s e
  if e.kind == EventPullRequest && !e.pullRequest.newWork && s.pullRequest.head != e.pullRequest.pullRequest.head then
    ({ out.1 with pullRequest.approval := { yes := true, head := s.pullRequest.head } }, out.2)
  else out

def ForwardNeedsCompletion (next : State → Event → State × List Effect) : Prop :=
  (next (priorState "") forwardHead).1.pullRequest.approval.yes = false

theorem recovery_requires_completion : ForwardNeedsCompletion step :=
  forward_without_completion_owes_review.1

theorem recovery_without_completion_refuted : ¬ ForwardNeedsCompletion recoverWithoutCompletion := by
  unfold ForwardNeedsCompletion
  decide +kernel


/-- The reviewer role belongs to the merge, the retro, or a review after the merge. -/
def finalReviewer (mergeRole : String) (lastPhase : Phase) : State :=
  { atMerge default with
    tasks := [task "a" [implementer, lineStep Merging mergeRole false false "",
      lineStep lastPhase Reviewer false false TypeReview] 2],
    rows := [], runs := [] }

def NoFinalRerun (next : State → Event → State × List Effect) (s : State) : Prop :=
  let out := next s forwardHead
  out.1.pullRequest.head = "h3" ∧ (out.1.tasks.getD 0 default).«at» = 2 ∧
    (out.1.tasks.getD 0 default).reruns = [] ∧ out.1.pullRequest.resetWhy = "" ∧
    out.2.any (·.kind == EffectOweTask) = false

theorem forward_skips_reviewer_at_merge : NoFinalRerun step (finalReviewer Reviewer Retro) := by
  unfold NoFinalRerun
  decide +kernel

theorem forward_skips_reviewer_at_retro : NoFinalRerun step (finalReviewer Merger Retro) := by
  unfold NoFinalRerun
  decide +kernel

theorem forward_skips_reviewer_after_merge : NoFinalRerun step (finalReviewer Merger Reviewing) := by
  unfold NoFinalRerun
  decide +kernel

def FinalRecoveryPlaces (next : State → Event → State × List Effect) : Prop :=
  NoFinalRerun next (finalReviewer Reviewer Retro) ∧
  NoFinalRerun next (finalReviewer Merger Retro) ∧
  NoFinalRerun next (finalReviewer Merger Reviewing)

theorem forward_skips_final_reviewer : FinalRecoveryPlaces step :=
  ⟨forward_skips_reviewer_at_merge, forward_skips_reviewer_at_retro, forward_skips_reviewer_after_merge⟩

/-- Put back the zero-only place check on the forward-recovery path. -/
def zeroOnlyRecovery (s : State) (e : Event) : State × List Effect := Id.run do
  let out := step s e
  if e.kind != EventPullRequest || e.pullRequest.newWork || out.1.pullRequest.head == s.pullRequest.head then
    return out
  let (ti, found) := taskIndex out.1.tasks e.pullRequest.task
  if !found then return out
  let t := out.1.tasks.getD ti default
  let pr := out.1.pullRequest
  let place := rolePlace t Reviewer
  if place == 0 || standing t != Merging || pr.state != PullRequestOpen || pr.approval.yes ||
      pr.resetWhy != "" || !t.reruns.isEmpty then
    return out
  let row := rowAt out.1.rows t.id place Reviewer
  let d := row.decision
  if completionDecided row d && d.state == DecisionApproved && d.head == s.pullRequest.head then
    return ({ out.1 with pullRequest.approval := { yes := true, head := d.head } }, out.2)
  let why := "no recorded approval names the prior head"
  let st := rerunAgain { s := { out.1 with pullRequest.resetWhy := why }, effects := out.2, «at» := e.«at» }
    ti why [place] false
  return (st.s, st.effects)

theorem zero_only_recovery_refuted :
    ¬ NoFinalRerun zeroOnlyRecovery (finalReviewer Reviewer Retro) ∧
    ¬ NoFinalRerun zeroOnlyRecovery (finalReviewer Merger Retro) ∧
    ¬ NoFinalRerun zeroOnlyRecovery (finalReviewer Merger Reviewing) := by
  unfold NoFinalRerun
  decide +kernel

theorem final_recovery_plant_refuted : ¬ FinalRecoveryPlaces zeroOnlyRecovery :=
  fun h => zero_only_recovery_refuted.1 h.1

def settledReviewRow : Row := priorReview VerdictPass

def settledReviewRun : Run := { run "a" 2 Reviewer 1 with pullRequest := 7 }

def boundReviewHead (row : Row) (entry : Run) : String :=
  settledApprovalHead (reviewAttestationApproved Reviewing row entry true) row entry

/-- Releasing a wait can bind only the selected reviewing run's completed decision and its own pull request. -/
theorem binding_names_the_completed_run (phase : Phase) (row : Row) (entry : Run) (ran : Bool)
    (h : settledApprovalHead (reviewAttestationApproved phase row entry ran) row entry ≠ "") :
    phase = Reviewing ∧ ran = true ∧ row.decision.entry = entry.entry ∧
      row.decision.state = DecisionApproved ∧ completionDecided row row.decision = true ∧ 0 < entry.pullRequest := by
  unfold settledApprovalHead at h
  split at h
  · rename_i guard
    simpa only [reviewAttestationApproved, Bool.and_eq_true, beq_iff_eq, decide_eq_true_eq,
      gt_iff_lt, and_assoc] using guard
  · exact absurd rfl h

theorem settled_review_uses_current_completion :
    boundReviewHead settledReviewRow settledReviewRun = "h2" := by decide +kernel

theorem settled_review_ignores_github_vote :
    boundReviewHead { settledReviewRow with decision.review := 31 } settledReviewRun = "" := by decide +kernel

theorem settled_review_ignores_earlier_entry :
    boundReviewHead settledReviewRow { settledReviewRun with entry := 2 } = "" := by decide +kernel

def bareApprovalBinds (row : Row) (entry : Run) : String :=
  settledApprovalHead (row.decision.state == DecisionApproved) row entry

def FromCurrentCompletion (bind : Row → Run → String) : Prop :=
  ∀ row entry, bind row entry ≠ "" →
    row.decision.entry = entry.entry ∧ completionDecided row row.decision = true ∧ 0 < entry.pullRequest

theorem settled_binding_requires_completion : FromCurrentCompletion boundReviewHead := by
  intro row entry h
  obtain ⟨_, _, hentry, _, hcompletion, hpull⟩ :=
    binding_names_the_completed_run Reviewing row entry true h
  exact ⟨hentry, hcompletion, hpull⟩

theorem stored_vote_binding_plant_refuted : ¬ FromCurrentCompletion bareApprovalBinds := by
  intro h
  let vote := { settledReviewRow with decision.review := 31 }
  have hbind : bareApprovalBinds vote settledReviewRun ≠ "" := by decide +kernel
  have hnot : completionDecided vote vote.decision ≠ true := by decide +kernel
  exact hnot (h vote settledReviewRun hbind).2.1

def FirstVerdictStands (locked : Bool → ReviewDecision → Run → Bool) : Prop :=
  locked true settledReviewRow.decision settledReviewRun = true ∧
    locked true { settledReviewRow.decision with state := DecisionChangesRequested } settledReviewRun = true ∧
    locked true { settledReviewRow.decision with review := 31 } settledReviewRun = false

theorem first_verdict_stands : FirstVerdictStands reviewAlreadyDecided := by
  unfold FirstVerdictStands
  decide +kernel

def replacesVerdicts (_ : Bool) (_ : ReviewDecision) (_ : Run) : Bool := false

theorem replaces_verdicts_refuted : ¬ FirstVerdictStands replacesVerdicts := by
  unfold FirstVerdictStands
  decide +kernel

def FinalHeadChecked (moved : PullRequest → Report → Bool) : Prop :=
  moved { pull "h2" "" with state := PullRequestClosed } { completion VerdictPass with commit := "h1" } = true ∧
    moved { pull "h2" "" with state := PullRequestMerged } { completion VerdictPass with commit := "h1" } = true

theorem final_heads_checked : FinalHeadChecked reviewHeadMoved := by
  unfold FinalHeadChecked
  decide +kernel

def checksOpenOnly (pr : PullRequest) (r : Report) : Bool :=
  pr.state == PullRequestOpen && reviewHeadMoved pr r

theorem checks_open_only_refuted : ¬ FinalHeadChecked checksOpenOnly := by
  unfold FinalHeadChecked
  decide +kernel

def ReturnBeforeReview (site : Task → Int64 → Bool → Bool → Bool → Report → Int64) : Prop :=
  site (task "a" line 3) 2 true true true (completion VerdictFail) = 2

theorem failure_returns_before_review : ReturnBeforeReview reportReturnSite := by
  unfold ReturnBeforeReview
  decide +kernel

def returnBeforeMerge (t : Task) (_ : Int64) (_ _ current : Bool) (r : Report) : Int64 :=
  if current then t.«at» else stepOfRole t r.role

theorem returns_before_merge_refuted : ¬ ReturnBeforeReview returnBeforeMerge := by
  unfold ReturnBeforeReview
  decide +kernel

def reviewReturnAt (steps : List LineStep) (merge review : Int64) : State :=
  let t := { task "a" steps merge with reruns := [review] }
  { issue [t] [run "a" review Reviewer 2] with pullRequest := pull "h2" MergeStateClean }

/-- The raw core accepts an explicitly supplied line the loader never constructs: the merge comes
before another plan step (`corerun/workflowcore/line.go:15–16,37–41`). -/
theorem raw_review_return_uses_rerun_place :
    let s := reviewReturnAt [implementer, merger, tester, reviewer, tester] 2 4
    let r := { completion VerdictFail with entry := 2, returnTo := 3 }
    let out := step s (NewReport 200 r)
    (¬ r.returnTo < (s.tasks.getD 0 default).«at») ∧
      out.2.all (fun f => f.kind != EffectRefuse) = true ∧ (out.1.tasks.getD 0 default).«at» = r.returnTo := by
  decide +kernel

/-- With the merge last, a return between the review and merge is refused while an earlier place
is accepted. The merge place is not the validation bound. -/
theorem review_return_does_not_use_merge_place :
    let s := reviewReturnAt [implementer, reviewer, tester, merger] 4 2
    let r := { completion VerdictFail with entry := 2, returnTo := 3 }
    let refused := step s (NewReport 200 r)
    let allowed := step s (NewReport 200 { r with returnTo := 1 })
    r.returnTo < (s.tasks.getD 0 default).«at» ∧
      refused.2.map (·.refuse.code) = ["RETURN_REFUSED"] ∧
      allowed.2.all (fun f => f.kind != EffectRefuse) = true ∧ (allowed.1.tasks.getD 0 default).«at» = 1 := by
  decide +kernel

def UnbackedApprovalCleared (discard : Stepping → Task → Bool × Stepping) : Prop :=
  let s := atMerge { yes := true, head := "h2" }
  let (discarded, st) := discard (stepping s) (s.tasks.getD 0 default)
  discarded = true ∧ st.s.pullRequest.approval.yes = false

/-- Checking approval can queue a review before the merger is told. The sender alone only writes its mark. -/
theorem tell_merger_can_queue_review :
    let s := atMerge { yes := true, head := "h2" }
    let st := stepping s
    (tellMergerApproval st 0).s.tasks = s.tasks ∧
      (tellMerger st 0).s.tasks ≠ s.tasks ∧
      ((tellMerger st 0).s.tasks.getD 0 default).reruns = [2] := by
  decide +kernel

def siblingRecoveryFixture : State :=
  { atMerge { yes := true, head := "prior" } with
    tasks := [{ task "a" line 2 with round := 7 }, task "b" line 3],
    rows := [priorReview VerdictPass, { priorReview VerdictPass with task := "b" }],
    pullRequest := { pull "h2" "behind" with approval := { yes := true, head := "prior" }, checks := "build" } }

def SiblingRecoveryKeepsApproval (recover : Stepping → Nat → Stepping) : Prop :=
  let s := siblingRecoveryFixture
  let out := (recover (stepping s) 1).s
  out.pullRequest = s.pullRequest ∧ out.tasks = s.tasks ∧
    roundWaits out (out.tasks.getD 0 default) = false

theorem sibling_recovery_keeps_approval : SiblingRecoveryKeepsApproval tellMerger := by
  unfold SiblingRecoveryKeepsApproval
  decide +kernel

def rebindsSiblingApproval (st : Stepping) (_ : Nat) : Stepping :=
  { st with s.pullRequest.approval := { yes := true, head := st.s.pullRequest.head } }

theorem sibling_rebinding_refuted : ¬ SiblingRecoveryKeepsApproval rebindsSiblingApproval := by
  unfold SiblingRecoveryKeepsApproval
  decide +kernel

/-- The loader rejects this state: a task with a merge step cannot be stored as passed.
`TestTheLoaderRefusesAStateThatBreaksTheMergeContract/a_task_that_merges_stored_passed`
checks both loading and event application. Without the loader premise, checking approval can queue an
unfinishable rerun on this raw model input. -/
theorem passed_merge_outside_loader_contract :
    let s := atMerge { yes := true, head := "h2" }
    let t := { s.tasks.getD 0 default with state := TaskPassed }
    let st := stepping { s with tasks := [t] }
    merges t = true ∧ t.state = TaskPassed ∧ ((tellMerger st 0).s.tasks.getD 0 default).reruns = [2] := by
  decide +kernel

/-- The saved GitHub vote at the retro before merge. The Go control is
`approval_materialized_test.go:53`, `entering_the_merge_step_with_the_saved_vote`. -/
def beforeMergeWithSavedVote : State :=
  let entryLine := [lineStep Planning Planner false false "", implementer, tester, reviewer,
    lineStep Retro Implementer false false "", merger]
  let saved := { (default : ReviewDecision) with
    state := DecisionApproved, head := "h2", review := 11, entry := 1 }
  { issue [task "a" entryLine 5] [run "a" 4 Reviewer 1, run "a" 5 Implementer 2] with
    pullRequest := { pull "h2" MergeStateClean with
      approval := { yes := true, head := "h2" }, resetWhy := "the head changed without a forward merge of main" },
    rows := [{ reviewRow saved with place := 4, commit := "", record := "" }] }

def retroEnteringMerge : Event :=
  NewReport 400 { reportOf "retro" Implementer "a" 2 "" "retro" with
    rating := 4, reason := "reviewed the plan", mustRate := true }

def SavedVoteQueuesOnlyReviewer (next : State → Event → State × List Effect) : Prop :=
  let t := (next beforeMergeWithSavedVote retroEnteringMerge).1.tasks.getD 0 default
  standing t = Merging ∧ t.state = TaskRunning ∧ t.reruns = [rolePlace t Reviewer] ∧
    (stepAt t (rolePlace t Reviewer)).1.role = Reviewer

theorem saved_vote_queues_only_reviewer : SavedVoteQueuesOnlyReviewer step := by
  unfold SavedVoteQueuesOnlyReviewer
  decide +kernel

theorem saved_vote_refutes_no_reruns :
    ((step beforeMergeWithSavedVote retroEnteringMerge).1.tasks.getD 0 default).reruns ≠ [] := by
  decide +kernel

def queuesWrongReview (edit : Task → Task) (s : State) (e : Event) : State × List Effect :=
  let out := step s e
  ({ out.1 with tasks := putTask out.1.tasks 0 (edit (out.1.tasks.getD 0 default)) }, out.2)

theorem wrong_review_role_refuted : ¬ SavedVoteQueuesOnlyReviewer (queuesWrongReview fun t => { t with reruns := [3] }) := by
  unfold SavedVoteQueuesOnlyReviewer
  decide +kernel

theorem second_review_rerun_refuted :
    ¬ SavedVoteQueuesOnlyReviewer (queuesWrongReview fun t => { t with reruns := [4, 4] }) := by
  unfold SavedVoteQueuesOnlyReviewer
  decide +kernel

theorem review_rerun_off_merge_refuted :
    ¬ SavedVoteQueuesOnlyReviewer (queuesWrongReview fun t => { t with «at» := 5 }) := by
  unfold SavedVoteQueuesOnlyReviewer
  decide +kernel

/-- The return has no explicit target. `step.go:460–467,801–807` returns to the merge if
the plan has no implementation. `workflowcore/line.go:30–43,174` creates the merge and assigns
implementation only by step type; `load.go:241–250` allows this running, nonwaiting task. -/
def reviewRerunReturn (withImplementation : Bool) : State :=
  let steps := if withImplementation then line else [reviewer, merger]
  let place := if withImplementation then 2 else 1
  let t := { task "a" steps (place + 1) with reruns := [place] }
  let row := { priorReview VerdictFail with place, decision.state := DecisionChangesRequested }
  { issue [t] [run "a" place Reviewer 1] with
    pullRequest := { pull "h2" MergeStateClean with approval := { yes := true, head := "h2" } },
    rows := [row], linked := [{ pull "l1" MergeStateClean with repo := "acme/lib", number := 9 }] }

def linkedObservationOfReturn : Event :=
  NewPullRequest 400 {
    task := "a", tells := false, cause := CauseMergeState,
    pullRequest := { pull "l1" MergeStateClean with repo := "acme/lib", number := 9 } }

def ReturnQueuesOnlyAtMerge (next : State → Event → State × List Effect) : Prop :=
  let own := (next (reviewRerunReturn false) linkedObservationOfReturn).1.tasks.getD 0 default
  let away := (next (reviewRerunReturn true) linkedObservationOfReturn).1.tasks.getD 0 default
  own.pass = 1 ∧ standing own = Merging ∧ own.state = TaskRunning ∧
    own.reruns = [rolePlace own Reviewer] ∧ (stepAt own (rolePlace own Reviewer)).1.role = Reviewer ∧
    away.pass = 1 ∧ standing away = Implementing ∧ away.reruns = []

theorem return_queues_only_at_merge : ReturnQueuesOnlyAtMerge step := by
  unfold ReturnQueuesOnlyAtMerge
  decide +kernel

theorem return_to_merge_refutes_empty :
    ((step (reviewRerunReturn false) linkedObservationOfReturn).1.tasks.getD 0 default).reruns = [1] := by
  decide +kernel

theorem return_wrong_role_refuted :
    ¬ ReturnQueuesOnlyAtMerge (queuesWrongReview fun t => { t with reruns := [2] }) := by
  unfold ReturnQueuesOnlyAtMerge
  decide +kernel

theorem return_second_rerun_refuted :
    ¬ ReturnQueuesOnlyAtMerge (queuesWrongReview fun t => { t with reruns := [1, 1] }) := by
  unfold ReturnQueuesOnlyAtMerge
  decide +kernel

theorem return_rerun_off_merge_refuted :
    ¬ ReturnQueuesOnlyAtMerge (queuesWrongReview fun t =>
      if standing t == Merging then t else { t with reruns := [rolePlace t Reviewer] }) := by
  unfold ReturnQueuesOnlyAtMerge
  decide +kernel

theorem unbacked_approval_cleared : UnbackedApprovalCleared discardUnbackedApproval := by
  unfold UnbackedApprovalCleared
  decide +kernel

def keepsUnbackedApproval (st : Stepping) (_ : Task) : Bool × Stepping := (false, st)

theorem keeps_unbacked_approval_refuted : ¬ UnbackedApprovalCleared keepsUnbackedApproval := by
  unfold UnbackedApprovalCleared
  decide +kernel

def staleReviewRerun : State :=
  let s := at_ 3 2 MergeStateClean
  { s with tasks := [{ s.tasks.getD 0 default with reruns := [2] }],
           pullRequest.approval := { yes := true, head := "h2" } }

def RerunDecisionMatchesEntry (current : State → Task → Row → Bool) : Prop :=
  let t := staleReviewRerun.tasks.getD 0 default
  current staleReviewRerun t settledReviewRow = false ∧
    current staleReviewRerun t { settledReviewRow with decision.entry := 2 } = true

theorem rerun_decision_matches_entry : RerunDecisionMatchesEntry reviewRerunDecisionCurrent := by
  unfold RerunDecisionMatchesEntry
  decide +kernel

def readsAnyRerunDecision (_ : State) (_ : Task) (_ : Row) : Bool := true

theorem reads_any_rerun_decision_refuted : ¬ RerunDecisionMatchesEntry readsAnyRerunDecision := by
  unfold RerunDecisionMatchesEntry
  decide +kernel

def reviewFailureOnMainTask : Task :=
  { task "a" line 2 with pullState := PullRequestMerged, joinAttempt := 3 }

def failedReviewOnMainRow : Row :=
  { priorReview VerdictFail with decision.state := DecisionChangesRequested }

def revokedBeforeMerge : Attestation :=
  { (default : Attestation) with
    task := "input", attester := "a", position := 2, entry := 1, attempt := 3, verdict := VerdictFail }

def OnMainRejoinNeedsRevocation (rejects : List Attestation → Phase → Task → Row → Bool) : Prop :=
  rejects [] Reviewing reviewFailureOnMainTask failedReviewOnMainRow = false ∧
    rejects [revokedBeforeMerge] Reviewing reviewFailureOnMainTask failedReviewOnMainRow = true ∧
    rejects [{ revokedBeforeMerge with entry := 2 }] Reviewing reviewFailureOnMainTask failedReviewOnMainRow = false

theorem on_main_rejoin_needs_revocation : OnMainRejoinNeedsRevocation waitingReviewRejected := by
  unfold OnMainRejoinNeedsRevocation
  decide +kernel

def allFailuresRejoin (_ : List Attestation) (_ : Phase) (_ : Task) (row : Row) : Bool :=
  row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested

theorem all_failures_rejoin_refuted : ¬ OnMainRejoinNeedsRevocation allFailuresRejoin := by
  unfold OnMainRejoinNeedsRevocation
  decide +kernel

def linkedFixture (current read : String) (draft : Bool) : State :=
  let base := at_ 2 1 MergeStateClean
  let pr := { pull current MergeStateClean with repo := "acme/lib", number := 9, draft }
  { base with linked := [pr], runs := base.runs.map fun run =>
      if run.role == Reviewer && read != "" then
        { run with linkedPulls := [⟨pr.repo, pr.number, read⟩] }
      else run }

def LinkedCompletionUsesLaunch (next : State → Event → State × List Effect) : Prop :=
  let e := NewReport 200 (completion VerdictPass)
  let noSnapshot := (next (linkedFixture "l1" "" false) e).1
  let same := (next (linkedFixture "l1" "l1" false) e).1
  let moved := (next (linkedFixture "l2" "l1" false) e).1
  let draft := (next (linkedFixture "l1" "" true) e).1
  (noSnapshot.tasks.getD 0 default).«at» = 2 ∧
    (noSnapshot.linked.getD 0 default).decision.state = "" ∧
    (same.tasks.getD 0 default).«at» = 3 ∧ (same.linked.getD 0 default).decision.head = "l1" ∧
    (moved.tasks.getD 0 default).«at» = 2 ∧ (moved.linked.getD 0 default).decision.head = "l1" ∧
    (draft.tasks.getD 0 default).«at» = 3

theorem linked_completion_uses_launch : LinkedCompletionUsesLaunch step := by
  unfold LinkedCompletionUsesLaunch
  decide +kernel

def inferLinkedHeads (fill : Bool) (s : State) (e : Event) : State × List Effect :=
  let reads := s.linked.filterMap fun pr =>
    if linkedInRound pr then some ({ repo := pr.repo, number := pr.number, head := pr.head } : PullRead) else none
  step { s with runs := s.runs.map fun r =>
    if r.role == Reviewer && r.linkedPulls.isEmpty == fill then { r with linkedPulls := reads } else r } e

theorem missing_snapshot_plant_refuted : ¬ LinkedCompletionUsesLaunch (inferLinkedHeads true) := by
  unfold LinkedCompletionUsesLaunch
  decide +kernel

theorem moved_link_plant_refuted : ¬ LinkedCompletionUsesLaunch (inferLinkedHeads false) := by
  unfold LinkedCompletionUsesLaunch
  decide +kernel

def RerunEvidencePosition (keep : State → Task → Row → Run → Report → List Attestation) : Prop :=
  let base := at_ 3 2 MergeStateClean
  let line := (base.tasks.getD 0 default).line.map fun step =>
    if step.role == Reviewer then { step with attests := true } else step
  let t := { base.tasks.getD 0 default with line, passedHead := "h1", reruns := [2] }
  let s := { base with tasks := [t], attests := true }
  let entry := { run "a" 2 Reviewer 2 with given := true }
  let r := { completion VerdictPass with entry := 2, commit := "h2" }
  (keep s t (priorReview VerdictPass) entry r).map (·.position) = [2]

theorem rerun_records_evidence_at_review :
    RerunEvidencePosition (fun s t row entry r => attestationsKeptAt s t row entry r entry.place) := by
  unfold RerunEvidencePosition
  decide +kernel

theorem rerun_evidence_at_merge_refuted : ¬ RerunEvidencePosition attestationsKept := by
  unfold RerunEvidencePosition
  decide +kernel

theorem rerun_approval_reads_review_site :
    let base := at_ 3 2 MergeStateClean
    let original := base.tasks.getD 0 default
    let line := original.line.map fun step =>
      if step.role == Reviewer then { step with attests := true } else step
    let t := { original with line, passedHead := "h1", reruns := [2] }
    let st := stepping { base with tasks := [t], attests := true }
    let row := reviewRow { (default : ReviewDecision) with head := "h1" }
    attestedInputs st.s t t.«at» = [] ∧
      ((approveAttestation st t row).2.s.evidence.map (·.position)) = [2] := by
  decide +kernel

theorem ordinary_approval_reads_task_site :
    let st := stepping (atMerge default)
    let t := st.s.tasks.getD 0 default
    let row := reviewRow { (default : ReviewDecision) with head := "h1" }
    reviewRerun t = false ∧ attestedInputs st.s t t.«at» = [] ∧
      (approveAttestation st t row).1 = true ∧ (approveAttestation st t row).2.s = st.s := by
  decide +kernel

def expiryFixture : State :=
  let base := at_ 2 1 "behind"
  let pr := { base.pullRequest with checks := "build", approval := { yes := true, head := "h2" } }
  { base with rows := [priorReview VerdictPass], pullRequest := pr }

def expiryNoticeOnly (next : State → Event → State × List Effect) : Prop :=
  let fact : PullRequestEvent := {
    task := "a", tells := false, cause := CauseDeferredReviewExpired,
    pullRequest := { expiryFixture.pullRequest with head := "h3" } }
  let out := next expiryFixture (NewPullRequest 300 fact)
  let after := next out.1 (NewPullRequest 400 fact)
  out.1.tasks = expiryFixture.tasks ∧ out.1.pullRequest = expiryFixture.pullRequest ∧
    out.2.map (·.kind) = [EffectNotice] ∧ (out.2.getD 0 default).notice.topic ≠ "" ∧ after.2 = []

theorem expiry_tells_without_settling : expiryNoticeOnly step := by
  unfold expiryNoticeOnly
  decide +kernel

def appliesExpiredObservation (s : State) (e : Event) : State × List Effect :=
  step s { e with pullRequest.cause := CauseMergeState }

theorem expired_observation_plant_refuted : ¬ expiryNoticeOnly appliesExpiredObservation := by
  unfold expiryNoticeOnly
  decide +kernel

def verificationReview (wait : String) : State :=
  let s := at_ 2 1 ""
  { s with tasks := [{ task "a" line 2 with wait }],
           rows := [{ reviewRow default with completed := 150, verdict := VerdictFail }] }

def verificationMergeRead : Event :=
  NewPullRequest 300 {
    task := "a", tells := false, cause := CauseMergeState,
    pullRequest := { pull "h2" MergeStateClean with mergeability := MergeabilityMergeable } }

def tellsStuckReview (effects : List Effect) : Bool :=
  effects.any fun f => f.kind == EffectNotice && f.notice.kind == NoticeReviewStuck && f.notice.task == "a"

def VerificationHoldsReview (next : State → Event → State × List Effect) : Prop :=
  let held := verificationReview WaitVerifying
  next held verificationMergeRead = (held, []) ∧
    tellsStuckReview (next (verificationReview WaitAttestation) verificationMergeRead).2 = true

theorem verification_holds_review : VerificationHoldsReview step := by
  unfold VerificationHoldsReview
  decide +kernel

/-- On this observation, ignore verification when deciding whether the review stands. -/
def settlesVerifyingReview (s : State) (e : Event) : State × List Effect :=
  let t := s.tasks.getD 0 default
  if t.wait == WaitVerifying then
    let out := step { s with tasks := putTask s.tasks 0 { t with wait := WaitAttestation } } e
    ({ out.1 with tasks := putTask out.1.tasks 0 { out.1.tasks.getD 0 default with wait := t.wait } }, out.2)
  else step s e

theorem old_standing_guard_tells_stuck :
    let s := verificationReview WaitVerifying
    let t := s.tasks.getD 0 default
    (standing t == Reviewing || reviewRerun t) = true ∧
      tellsStuckReview (settlesVerifyingReview s verificationMergeRead).2 = true := by
  decide +kernel

theorem verification_guard_plant_refuted : ¬ VerificationHoldsReview settlesVerifyingReview := by
  unfold VerificationHoldsReview
  decide +kernel

def ownerRecoveryAtMerge (ownerStep : Bool) : State :=
  { issue [task "a" [{ reviewer with owner := ownerStep }, merger] 2] [] with
    pullRequest := pull "h2" MergeStateClean }

def OwnerRecoveryHolds (next : State → Event → State × List Effect) : Prop :=
  let out := next (ownerRecoveryAtMerge true) forwardHead
  let t := out.1.tasks.getD 0 default
  let notices := out.2.filter fun f => f.kind == EffectNotice && f.notice.kind == NoticeReviewStuck
  t.«at» = 2 ∧ t.state = TaskRunning ∧ t.reruns = [] ∧ out.1.pullRequest.head = "h3" ∧
    out.1.pullRequest.approval.yes = false ∧ out.1.pullRequest.mergerTold = "hold@h3" ∧
    out.1.pullRequest.resetWhy = "no reviewer step can run again before this merge" ∧
    notices.map (fun f => (f.notice.to, f.notice.task, f.notice.place, f.notice.why)) =
      [(out.1.owner, "a", 2, "Do not merge pull request acme/app#7 now: no reviewer step can run again before this merge.")] ∧
    (next out.1 forwardHead).2 = []

theorem owner_recovery_holds_at_merge : OwnerRecoveryHolds step := by
  unfold OwnerRecoveryHolds
  decide +kernel

theorem ordinary_recovery_owes_reviewer :
    let out := step (ownerRecoveryAtMerge false) forwardHead
    (out.1.tasks.getD 0 default).reruns = [1] ∧
      out.2.any (fun f => f.kind == EffectOweTask && f.owe.role == Reviewer && f.owe.place == 1) = true ∧
      tellsStuckReview out.2 = false := by
  decide +kernel

/-- Omit the owner exclusion for the recovery, then restore the line without discarding the queued work. -/
def queuesOwnerRecovery (s : State) (e : Event) : State × List Effect :=
  let t := s.tasks.getD 0 default
  let out := step { s with tasks := putTask s.tasks 0 { t with line := t.line.map fun x => { x with owner := false } } } e
  let queued := out.1.tasks.getD 0 default
  ({ out.1 with tasks := putTask out.1.tasks 0 { queued with line := t.line } }, out.2)

theorem old_owner_recovery_queues :
    let out := queuesOwnerRecovery (ownerRecoveryAtMerge true) forwardHead
    (out.1.tasks.getD 0 default).reruns = [1] := by
  decide +kernel

theorem owner_recovery_plant_refuted : ¬ OwnerRecoveryHolds queuesOwnerRecovery := by
  unfold OwnerRecoveryHolds
  decide +kernel

def ownerRecoveryBeforeMerge : Stepping :=
  let retro := lineStep Retro Implementer false false ""
  let t := task "a" [{ reviewer with owner := true }, retro, merger] 2
  stepping { issue [t] [] with
    pullRequest := { pull "h3" MergeStateClean with mergerTold := "hold@h2" } }

def CarryClearsOnlyForUnavailable (carry : Stepping → Nat → String → Bool → Stepping) : Prop :=
  let owner := ownerRecoveryBeforeMerge
  let unchanged := { owner with s.pullRequest.resetWhy := "no reviewer step can run again before this merge" }
  let ordinary := stepping { ownerRecoveryAtMerge false with pullRequest.mergerTold := "hold@h2" }
  let newlyHeld := (carry owner 0 "h2" true).s.pullRequest
  let alreadyHeld := (carry unchanged 0 "h2" true).s.pullRequest
  let rerun := (carry ordinary 0 "h2" false).s.pullRequest
  (newlyHeld.resetWhy, newlyHeld.mergerTold) = ("no reviewer step can run again before this merge", "") ∧
    (alreadyHeld.resetWhy, alreadyHeld.mergerTold) = (unchanged.s.pullRequest.resetWhy, "hold@h2") ∧
    (rerun.resetWhy, rerun.mergerTold) = ("no recorded approval names the prior head", "hold@h2")

theorem carry_clears_only_for_unavailable :
    CarryClearsOnlyForUnavailable (fun st ti head discarded => carryLegacyApproval st ti head discarded) := by
  unfold CarryClearsOnlyForUnavailable
  decide +kernel

theorem checked_owner_recovery_changes_old_mark :
    let st := stepping { ownerRecoveryAtMerge true with
      pullRequest.approval := { yes := true, head := "h2" }, pullRequest.mergerTold := "hold@h2" }
    (checkMergerApproval st 0).2.s.pullRequest.mergerTold ≠ st.s.pullRequest.mergerTold := by
  decide +kernel

def clearsMarkOnAnyRecoveryReason (st : Stepping) (ti : Nat) (head : String) (discarded : Bool) : Stepping :=
  let out := carryLegacyApproval st ti head discarded
  if out.s.pullRequest.resetWhy != st.s.pullRequest.resetWhy then { out with s.pullRequest.mergerTold := "" } else out

theorem broad_recovery_clear_plant_refuted : ¬ CarryClearsOnlyForUnavailable clearsMarkOnAnyRecoveryReason := by
  unfold CarryClearsOnlyForUnavailable
  decide +kernel

def deferredRecoveryAtRetro : State :=
  let retro := lineStep Retro Implementer false false ""
  let t := { task "a" [reviewer, retro, merger] 2 with
    pullState := PullRequestOpen, pullRepo := "acme/app", pullNumber := 7 }
  { issue [t] [run "a" 2 Implementer 2] with
    pullRequest := { pull "h2" MergeStateClean with approval := { yes := true, head := "h2" } } }

def deferredReviewerStarts (effects : List Effect) : Nat :=
  (effects.filter fun f => f.kind == EffectOweTask && f.owe.role == Reviewer && f.owe.place == 1).length

def DeferredRecoveryQueuesAtMerge (next : State → Event → State × List Effect) : Prop :=
  let (retro, effects) := next deferredRecoveryAtRetro forwardHead
  let t := retro.tasks.getD 0 default
  let entered (state : String) := next
    { retro with pullRequest.state := state, tasks := [{ t with pullState := state }] }
    { retroEnteringMerge with report.commit := "h3" }
  let onlyReviewer (out : State × List Effect) : Prop :=
    let u := out.1.tasks.getD 0 default
    u.«at» = 3 ∧ u.state = TaskRunning ∧ u.reruns = [1] ∧
      deferredReviewerStarts out.2 = 1 ∧ out.2.all (·.kind != EffectTakeMerge) = true
  t.«at» = 2 ∧ t.reruns = [] ∧ deferredReviewerStarts effects = 0 ∧
    retro.pullRequest.approval.yes = false ∧ retro.pullRequest.resetWhy = "no recorded approval names the prior head" ∧
    onlyReviewer (entered PullRequestOpen) ∧ onlyReviewer (entered PullRequestMerged)

theorem deferred_recovery_queues_at_merge : DeferredRecoveryQueuesAtMerge step := by
  unfold DeferredRecoveryQueuesAtMerge
  decide +kernel

/-- Reproduce the old write: put the deferred reviewer directly on the task while it is still at retro. -/
def queuesDeferredReviewEarly (s : State) (e : Event) : State × List Effect :=
  let out := step s e
  let t := out.1.tasks.getD 0 default
  let (place, eligible) := legacyReviewPlace t (mergePlace t)
  if standing t != Merging && eligible && out.1.pullRequest.resetWhy == missingPriorApproval then
    ({ out.1 with tasks := putTask out.1.tasks 0 { t with reruns := [place] } }, out.2)
  else out

theorem early_deferred_recovery_plant_refuted : ¬ DeferredRecoveryQueuesAtMerge queuesDeferredReviewEarly := by
  unfold DeferredRecoveryQueuesAtMerge
  decide +kernel

#print axioms github_review_inert
#print axioms github_approval_refuted
#print axioms github_dismissal_refuted
#print axioms github_changes_refuted
#print axioms approval_from_completion
#print axioms changes_from_completion
#print axioms refusing_incomplete_decisions
#print axioms conflict_waits_for_merge_state
#print axioms forward_restores_completed_approval
#print axioms recovery_requires_completion
#print axioms recovery_without_completion_refuted
#print axioms forward_skips_final_reviewer
#print axioms final_recovery_plant_refuted
#print axioms settled_binding_requires_completion
#print axioms stored_vote_binding_plant_refuted
#print axioms saved_vote_queues_only_reviewer
#print axioms return_queues_only_at_merge
#print axioms return_wrong_role_refuted
#print axioms return_second_rerun_refuted
#print axioms return_rerun_off_merge_refuted
#print axioms linked_completion_uses_launch
#print axioms missing_snapshot_plant_refuted
#print axioms moved_link_plant_refuted
#print axioms rerun_records_evidence_at_review
#print axioms rerun_evidence_at_merge_refuted
#print axioms rerun_approval_reads_review_site
#print axioms ordinary_approval_reads_task_site
#print axioms sibling_recovery_keeps_approval
#print axioms sibling_rebinding_refuted
#print axioms verification_holds_review
#print axioms old_standing_guard_tells_stuck
#print axioms verification_guard_plant_refuted
#print axioms owner_recovery_holds_at_merge
#print axioms ordinary_recovery_owes_reviewer
#print axioms owner_recovery_plant_refuted
#print axioms old_owner_recovery_queues
#print axioms carry_clears_only_for_unavailable
#print axioms checked_owner_recovery_changes_old_mark
#print axioms raw_review_return_uses_rerun_place
#print axioms review_return_does_not_use_merge_place
#print axioms broad_recovery_clear_plant_refuted
#print axioms deferred_recovery_queues_at_merge
#print axioms early_deferred_recovery_plant_refuted

end Workflow.Witnesses.Round
