import Cores.Workflow.Review

/-!
# The review round

Only a review completion supplies a verdict, and the round reads only the task's own pull request.
The rule states which stored verdicts count, when their approval stands, and when merge-state evidence is needed.
-/

namespace Workflow.RoundRules

/-- doc.go line 730: a run of null mergeable reads two or more of which span 90 seconds from the first to the state's
read, or whose first is 30 minutes old at `t`. -/
def NullRunOutlived (pr : PullRequest) (t : Core.Time) : Prop :=
  1 ≤ pr.nullMergeableReads ∧ pr.nullMergeableSince ≠ 0 ∧
    (2 ≤ pr.nullMergeableReads ∧ nullMergeableFloor ≤ pr.stateReadAt - pr.nullMergeableSince ∨
      nullMergeableTellAfter ≤ t - pr.nullMergeableSince)

instance (pr : PullRequest) (t : Core.Time) : Decidable (NullRunOutlived pr t) := by
  unfold NullRunOutlived; infer_instance

/-- doc.go lines 727-733, the merge state at time `t`: clean, unstable or has_hooks end the round; unread, a first
conflicting read of the head, or no checks wait quietly; other than blocked or unknown is told. Blocked or unknown read
their evidence as unread unless EvidenceReadAt is StateReadAt: checks running wait quietly; UNKNOWN with a run of null
reads that outlived its bound is told (mergeable-null); unknown, not MERGEABLE, no rollup or an unread count wait
quietly; open review requests are told (review-requested); else the round ends. -/
def mergeAt (pr : PullRequest) (t : Core.Time) : MergeOutcome :=
  if pr.mergeState = MergeStateClean ∨ pr.mergeState = MergeStateUnstable ∨ pr.mergeState = MergeStateHasHooks then
    .mergeEndsRound
  else if pr.mergeState = "" ∨ pr.conflictRead ≠ "" ∧ pr.conflictRead = pr.head ∨ pr.checks = "" then
    .mergeWaitsQuietly
  else if pr.mergeState ≠ MergeStateBlocked ∧ pr.mergeState ≠ MergeStateUnknown then
    .mergeWaitsTold
  else if pr.evidenceReadAt = pr.stateReadAt ∧ pr.headChecks = HeadChecksRunning then
    .mergeWaitsQuietly
  else if pr.mergeability = MergeabilityUnknown ∧ pr.evidenceReadAt = pr.stateReadAt ∧ NullRunOutlived pr t then
    .mergeWaitsToldNullMergeable
  else if pr.mergeState = MergeStateUnknown ∨ pr.mergeability ≠ MergeabilityMergeable ∨
      pr.evidenceReadAt ≠ pr.stateReadAt ∨ pr.headChecks = "" ∨ pr.reviewRequestsRead = false then
    .mergeWaitsQuietly
  else if 0 < pr.reviewRequests then
    .mergeWaitsToldReviewRequested
  else .mergeEndsRound

theorem ite_t {α : Type} {c : Prop} [Decidable c] {a b : α} (h : c) : (if c then a else b) = a := by
  simp [h]

theorem ite_f {α : Type} {c : Prop} [Decidable c] {a b : α} (h : ¬ c) : (if c then a else b) = b := by
  simp [h]

theorem nullOutlived_iff (pr : PullRequest) (t : Core.Time) :
    nullOutlived pr.nullMergeableReads pr.nullMergeableSince pr.stateReadAt t = true ↔ NullRunOutlived pr t := by
  unfold nullOutlived NullRunOutlived
  by_cases h : pr.nullMergeableReads < 1 ∨ pr.nullMergeableSince = 0
  · have hb : (decide (pr.nullMergeableReads < 1) || pr.nullMergeableSince == 0) = true := by
      simpa using h
    rw [ite_t hb]
    simp only [Bool.false_eq_true, false_iff]
    rintro ⟨h1, h2, -⟩
    rcases h with h | h
    · exact absurd h1 (Int64.not_le.mpr h)
    · exact h2 h
  · have hb : (decide (pr.nullMergeableReads < 1) || pr.nullMergeableSince == 0) = false := by
      simpa using h
    rw [ite_f (by rw [hb]; decide)]
    simp only [not_or] at h
    simp only [Bool.or_eq_true, Bool.and_eq_true, decide_eq_true_eq, ge_iff_le]
    exact ⟨fun hh => ⟨Int64.not_lt.mp h.1, h.2, hh⟩, fun hh => hh.2.2⟩

theorem mergeOutcomeOf_eq (pr : PullRequest) (t : Core.Time) : mergeOutcomeOf pr t = mergeAt pr t := by
  have hN := nullOutlived_iff pr t
  unfold mergeOutcomeOf mergeAt
  simp only [Id.run, pure, Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq, Bool.and_eq_true, or_assoc]
  by_cases h1 : pr.mergeState = MergeStateClean ∨ pr.mergeState = MergeStateUnstable ∨
    pr.mergeState = MergeStateHasHooks
  · rw [ite_t h1, ite_t h1]
  rw [ite_f h1, ite_f h1]
  by_cases h2 : pr.mergeState = "" ∨ ¬pr.conflictRead = "" ∧ pr.conflictRead = pr.head ∨ pr.checks = ""
  · rw [ite_t h2, ite_t h2]
  rw [ite_f h2, ite_f h2]
  by_cases h3 : ¬pr.mergeState = MergeStateBlocked ∧ ¬pr.mergeState = MergeStateUnknown
  · rw [ite_t h3, ite_t h3]
  rw [ite_f h3, ite_f h3]
  by_cases hf : pr.evidenceReadAt = pr.stateReadAt
  · simp only [hf, not_true_eq_false, ite_false, true_and, false_or]
    by_cases h4 : pr.headChecks = HeadChecksRunning
    · rw [ite_t h4, ite_t h4]
    rw [ite_f h4, ite_f h4]
    simp only [hN, Bool.not_eq_true', gt_iff_lt]
  · simp only [hf, false_and, ite_false, not_false_eq_true, true_or, or_true, ite_true]
    have hr : ¬ ("" = HeadChecksRunning) := by simp [HeadChecksRunning]
    have hn : nullOutlived 0 0 pr.stateReadAt t = false := by unfold nullOutlived; simp
    simp only [hr, hn, ite_false, and_false, Bool.false_eq_true]

/-! ## One pull request's round -/

/-- A completion supplies both its time and the commit it reviewed. -/
def Completed (row : Row) : Prop := row.completed ≠ 0 ∧ row.commit ≠ ""

instance (row : Row) : Decidable (Completed row) := by unfold Completed; infer_instance

/-- doc.go lines 717-718 and 725: a push the pull request holds that leaves its head or names none it replaced, a
deletion aside, is code on its way. -/
def CodeOnItsWay (pr : PullRequest) : Prop :=
  ∃ p ∈ pr.pushes, p.sha ≠ noCommit ∧ (p.before = "" ∨ p.before = pr.head)

instance (pr : PullRequest) : Decidable (CodeOnItsWay pr) := by unfold CodeOnItsWay; infer_instance

/-- INFRA-3570 spec v117, R13 (the owner's answer to D7): the approval of the task's own pull request reads yes. -/
def Reads (pr : PullRequest) : Prop := pr.approval.yes = true

/-- For the task's own pull request, an approval stands across a merge of main but not a new-work reset. -/
def Stands (pr : PullRequest) (own : Bool) (head : String) : Prop :=
  head ≠ "" ∧ (own = true ∧ Reads pr ∧ head = pr.approval.head ∨ own = false ∧ head = pr.head) ∧ ¬ CodeOnItsWay pr

instance (pr : PullRequest) (own : Bool) (head : String) : Decidable (Stands pr own head) := by
  unfold Stands Reads; infer_instance

/-- doc.go line 725: an approval of `head` is set aside where it does not stand and no code is on its way. -/
def SetAside (pr : PullRequest) (own : Bool) (head : String) : Prop :=
  head ≠ "" ∧ ¬ Stands pr own head ∧ ¬ CodeOnItsWay pr

instance (pr : PullRequest) (own : Bool) (head : String) : Decidable (SetAside pr own head) := by
  unfold SetAside; infer_instance

/-- doc.go line 722: a confirmed conflict, the conflicting head the pull request's head. -/
def ConflictConfirmed (pr : PullRequest) : Prop := pr.conflictingHead ≠ "" ∧ pr.conflictingHead = pr.head

instance (pr : PullRequest) : Decidable (ConflictConfirmed pr) := by unfold ConflictConfirmed; infer_instance

/-- A standing approval waits if the state does not end the round or the head is in a confirmed conflict. -/
def WaitsOnMergeState (d : ReviewDecision) (pr : PullRequest) (own : Bool) : Prop :=
  pr.state = PullRequestOpen ∧ d.state = DecisionApproved ∧ Stands pr own d.head ∧
    (ConflictConfirmed pr ∨ mergeAt pr pr.stateReadAt ≠ .mergeEndsRound)

instance (d : ReviewDecision) (pr : PullRequest) (own : Bool) : Decidable (WaitsOnMergeState d pr own) := by
  unfold WaitsOnMergeState; infer_instance

/-- The persisted decision must agree with the completion; a GitHub review never satisfies this rule. -/
def CompletionDecides (row : Row) (d : ReviewDecision) : Prop :=
  Completed row ∧ d.head = row.commit ∧ 0 < d.entry ∧ d.review = 0 ∧ d.person = false ∧
    (row.verdict = VerdictPass ∧ d.state = DecisionApproved ∨
      row.verdict = VerdictFail ∧ d.state = DecisionChangesRequested)

instance (row : Row) (d : ReviewDecision) : Decidable (CompletionDecides row d) := by
  unfold CompletionDecides; infer_instance

theorem completionDecided_iff (row : Row) (d : ReviewDecision) :
    completionDecided row d = true ↔ CompletionDecides row d := by
  simp [completionDecided, CompletionDecides, Completed, Bool.and_eq_true, Bool.or_eq_true, and_assoc]

def DecisionFor (row : Row) (d : ReviewDecision) (own : Bool) : Prop :=
  if own then CompletionDecides row d else d.state ≠ ""

instance (row : Row) (d : ReviewDecision) (own : Bool) : Decidable (DecisionFor row d own) := by
  unfold DecisionFor
  infer_instance

theorem decisionFor_iff (row : Row) (d : ReviewDecision) (own : Bool) :
    (if own then completionDecided row d else d.state != "") = true ↔ DecisionFor row d own := by
  cases own <;> simp [DecisionFor, completionDecided_iff]

/-- doc.go lines 714-725, one pull request's round at time `t` on the reviewer's row `row`, with decision `d`; `own`
where it is the issue's own pull request. Its outcome, and where stuck, its cause. -/
def pullRule (t : Core.Time) (row : Row) (d : ReviewDecision) (pr? : Option PullRequest) (own : Bool) :
    RoundOutcome × StuckCause :=
  if DecisionFor row d own ∧ d.state = DecisionChangesRequested then
    (.roundRejected, .stuckNone)
  else match pr? with
  | none => (.roundOpen, .stuckNone)
  | some pr =>
    if DecisionFor row d own ∧ d.state = DecisionApproved ∧ Stands pr own d.head then
      if pr.state = PullRequestClosed then (.roundOpen, .stuckNone)
      else if pr.state = PullRequestMerged then (.roundApproved, .stuckNone)
      else if deferredFor row pr = true then (.roundOpen, .stuckNone)
      else if ¬ WaitsOnMergeState d pr own then (.roundApproved, .stuckNone)
      else if (mergeAt pr t).told = false then (.roundOpen, .stuckNone)
      else (.roundStuck, .stuckMergeState)
    else if ¬ Completed row then (.roundOpen, .stuckNone)
    else if ¬ DecisionFor row d own then (.roundStuck, .stuckUndecided)
    else if SetAside pr own d.head then (.roundStuck, .stuckApprovedOtherCode)
    else (.roundOpen, .stuckNone)

theorem codeOnItsWay_iff (pr : PullRequest) : codeOnItsWay pr = true ↔ CodeOnItsWay pr := by
  unfold codeOnItsWay CodeOnItsWay
  simp [List.any_eq_true, Bool.and_eq_true, bne_iff_ne, Bool.or_eq_true, beq_iff_eq]

theorem approvalStands_iff (pr : PullRequest) (own : Bool) (h : String) :
    approvalStands pr own h = true ↔ Stands pr own h := by
  unfold approvalStands Stands Reads
  rw [← codeOnItsWay_iff]
  simp [Bool.and_eq_true, bne_iff_ne, beq_iff_eq, and_assoc, Bool.or_eq_true]

theorem approvalSetAside_iff (pr : PullRequest) (own : Bool) (h : String) :
    approvalSetAside pr own h = true ↔ SetAside pr own h := by
  unfold approvalSetAside SetAside
  rw [← codeOnItsWay_iff, ← approvalStands_iff]
  simp [Bool.and_eq_true, bne_iff_ne, and_assoc]

theorem roundWaits_iff (d : ReviewDecision) (pr : PullRequest) (own : Bool) :
    roundWaitsOnMergeState d pr own = true ↔ WaitsOnMergeState d pr own := by
  unfold roundWaitsOnMergeState WaitsOnMergeState conflictRound ConflictConfirmed
  rw [mergeOutcomeOf_eq, ← approvalStands_iff]
  simp [Bool.and_eq_true, bne_iff_ne, beq_iff_eq, Bool.or_eq_true, and_assoc]

theorem pullRound_rule (t : Core.Time) (row : Row) (d : ReviewDecision) (pr? : Option PullRequest) (own : Bool) :
    ((pullRound t row d pr? own).outcome, (pullRound t row d pr? own).cause) = pullRule t row d pr? own := by
  have hCompleted : (!(row.completed != 0 && row.commit != "")) = true ↔ ¬ Completed row := by
    by_cases hz : row.completed = 0 <;> simp [Completed, hz]
  have hDecided : (!(if own then completionDecided row d else d.state != "")) = true ↔ ¬ DecisionFor row d own := by
    rw [← decisionFor_iff]
    cases own <;> simp
  have hWaits (pr : PullRequest) : (!roundWaitsOnMergeState d pr own) = true ↔ ¬ WaitsOnMergeState d pr own := by
    rw [← roundWaits_iff]
    simp
  have hTold (pr : PullRequest) :
      (!(mergeOutcomeOf pr t).told) = true ↔ (mergeAt pr t).told = false := by
    rw [mergeOutcomeOf_eq, Bool.not_eq_true']
  unfold pullRound pullRule
  simp only [Id.run, pure, hCompleted, hDecided, hWaits, hTold, Bool.and_eq_true, beq_iff_eq,
    decisionFor_iff, approvalStands_iff, approvalSetAside_iff, bne_iff_ne, and_assoc]
  cases pr? <;> dsimp only <;> (repeat' split) <;> first
    | rfl
    | (exfalso; simp_all only [hCompleted, hDecided, hWaits, hTold, Bool.not_eq_true', Bool.and_eq_true,
        Bool.or_eq_true, beq_iff_eq, bne_iff_ne, not_true_eq_false, not_false_eq_true, and_assoc])

/-! ## The round of a task -/

/-- A pull request's round as the round of `T` reads it: its outcome, where stuck its cause, and which pull request it
is, 0 the issue's own and `i + 1` the one at index `i` of `Linked`. -/
abbrev Judged := RoundOutcome × StuckCause × Nat

private def ReviewAt (T : Task) (place : Int64) : Prop :=
  let found := stepAt T place
  let step := found.1
  found.2 = true ∧ step.owner = false ∧ step.phase ≠ Accepting ∧
    (step.phase = Reviewing ∨ step.type = TypeReview)

private instance (T : Task) (place : Int64) : Decidable (ReviewAt T place) := by
  unfold ReviewAt
  infer_instance

private theorem reviewAt_iff (T : Task) (place : Int64) :
    ((stepAt T place).2 && reviewStep (stepAt T place).1) = true ↔ ReviewAt T place := by
  rcases h : stepAt T place with ⟨step, ok⟩
  simp [ReviewAt, h, reviewStep, Bool.and_eq_true, Bool.or_eq_true, Bool.not_eq_true', and_assoc]

private def ActiveReview (T : Task) : Prop :=
  if standing T = Reviewing ∨ standing T = StepPhase then ReviewAt T T.«at»
  else if standing T = Merging then
    match T.reruns.head? with
    | some place => ReviewAt T place
    | none => False
  else False

private instance (T : Task) : Decidable (ActiveReview T) := by
  unfold ActiveReview
  split
  · infer_instance
  · split
    · split <;> infer_instance
    · infer_instance

private theorem activeReview_iff (T : Task) : (currentReviewStep T).2.2 = true ↔ ActiveReview T := by
  have hs : (standing T == Reviewing || standing T == StepPhase) = true ↔
      standing T = Reviewing ∨ standing T = StepPhase := by simp [Bool.or_eq_true]
  unfold currentReviewStep ActiveReview
  dsimp only
  by_cases hS : standing T = Reviewing ∨ standing T = StepPhase
  · rw [if_pos (hs.mpr hS), if_pos hS]
    rcases he : stepAt T T.«at» with ⟨step, ok⟩
    simpa only [he] using reviewAt_iff T T.«at»
  · rw [if_neg (fun h => hS (hs.mp h)), if_neg hS]
    by_cases hM : standing T = Merging
    · have hb : (standing T == Merging) = true := by simpa using hM
      rw [if_pos hb, if_pos hM]
      cases he : T.reruns.head? with
      | none => simp
      | some place =>
        rcases he' : stepAt T place with ⟨step, ok⟩
        simpa only [he'] using reviewAt_iff T place
    · have hb : ¬ ((standing T == Merging) = true) := by simpa using hM
      simp only [hb, hM, ↓reduceIte, Bool.false_eq_true]

/-- A review or its rerun stands only when it is not held for verification. -/
def RoundStands (T : Task) : Prop :=
  T.wait ≠ WaitVerifying ∧ ActiveReview T

instance (T : Task) : Decidable (RoundStands T) := by unfold RoundStands; infer_instance

theorem roundStands_iff (T : Task) : roundStands T = true ↔ RoundStands T := by
  unfold roundStands RoundStands
  simp only [Bool.and_eq_true, bne_iff_ne, activeReview_iff]

/-- A decision for a rerun is not evidence until it belongs to the active rerun entry. -/
def CurrentRerunDecision (s : State) (T : Task) (row : Row) : Prop :=
  reviewRerun T = true →
    let run := entryRun s.runs T.id row.place row.role
    run.2 = true ∧ row.decision.entry = run.1.entry

instance (s : State) (T : Task) (row : Row) : Decidable (CurrentRerunDecision s T row) := by
  unfold CurrentRerunDecision
  infer_instance

theorem reviewRerunDecisionCurrent_iff (s : State) (T : Task) (row : Row) :
    reviewRerunDecisionCurrent s T row = true ↔ CurrentRerunDecision s T row := by
  cases h : reviewRerun T <;> simp [reviewRerunDecisionCurrent, CurrentRerunDecision, h]

/-- No launch snapshot can authorize a linked verdict, even when a legacy row supplies one. -/
theorem linked_decision_needs_snapshot (row : Row) (entry : Run) (pr : PullRequest)
    (h : entry.linkedPulls = []) : linkedRoundDecision row entry pr = default := by
  simp [linkedRoundDecision, h]

/-- A usable linked verdict names both this completion's entry and a checked launch head. -/
theorem linked_decision_names_launch (row : Row) (entry : Run) (pr : PullRequest)
    (h : (linkedRoundDecision row entry pr).state ≠ "") :
    CompletionDecides row row.decision ∧
      (linkedRoundDecision row entry pr).entry = entry.entry ∧
      ∃ read ∈ entry.linkedPulls, read.number = pr.number ∧
        read.head = (linkedRoundDecision row entry pr).head ∧ linkedRepoEqual read.repo pr.repo = true := by
  unfold linkedRoundDecision at h
  dsimp only at h
  split at h
  · rename_i ok
    simp only [linkedRoundDecision, ok, ↓reduceIte]
    simp only [Bool.and_eq_true, completionDecided_iff, beq_iff_eq, and_assoc] at ok
    obtain ⟨hc, _, he, _, _, _, _, hm⟩ := ok
    obtain ⟨read, hmem, hread⟩ := List.any_eq_true.mp hm
    simp only [Bool.and_eq_true, beq_iff_eq] at hread
    exact ⟨hc, he, read, hmem, hread.1.2, hread.1.1, hread.2⟩
  · exact (h rfl).elim

def linkedRules (t : Core.Time) (row : Row) (entry : Run) : List PullRequest → Nat → Judged → Judged
  | [], _, current => current
  | pr :: rest, index, current =>
    if linkedInRound pr then
      let r := pullRule t row (linkedRoundDecision row entry pr) (some pr) false
      let next : Judged := (r.1, r.2, index)
      if next.1 == .roundRejected then next
      else
        let replace := next.1 == .roundStuck && current.1 != .roundStuck ||
          next.1 == .roundOpen && current.1 == .roundApproved
        linkedRules t row entry rest (index + 1) (if replace then next else current)
    else linkedRules t row entry rest (index + 1) current

private def ApprovesWithoutPull (s : State) (T : Task) (row : Row) : Prop :=
  s.pullRequest.state = "" ∧ standing T = StepPhase ∧
    row.decision.state = DecisionApproved ∧ CompletionDecides row row.decision

private instance (s : State) (T : Task) (row : Row) : Decidable (ApprovesWithoutPull s T row) := by
  unfold ApprovesWithoutPull
  infer_instance

private theorem approvesWithoutPull_iff (s : State) (T : Task) (row : Row) :
    (s.pullRequest.state == "" && standing T == StepPhase && completionApproves row row.commit) = true ↔
      ApprovesWithoutPull s T row := by
  simp only [completionApproves, ApprovesWithoutPull, Bool.and_eq_true, beq_iff_eq,
    completionDecided_iff, and_assoc]
  exact ⟨fun ⟨hs, hp, hd, _, hc⟩ => ⟨hs, hp, hd, hc⟩,
    fun ⟨hs, hp, hd, hc⟩ => ⟨hs, hp, hd, hc.2.1, hc⟩⟩

private def ownRule (s : State) (T : Task) (row : Row) (t : Core.Time) : Judged :=
  let r := pullRule t row row.decision
    (if s.pullRequest.state ≠ "" ∧ taskOwnsApproval T s.pullRequest = true then some s.pullRequest else none) true
  (if ApprovesWithoutPull s T row then .roundApproved else r.1, r.2, 0)

def roundRule (s : State) (T : Task) (row : Row) (t : Core.Time) : Judged :=
  if ¬ (RoundStands T ∧ CurrentRerunDecision s T row) then (.roundOpen, .stuckNone, 0)
  else
    let initial := ownRule s T row t
    if initial.1 == .roundRejected || !worksLinks T then initial
    else linkedRules t row (entryRun s.runs T.id row.place row.role).1 s.linked 1 initial

/-- A round as the round of `T` reads it. -/
def judged (r : Round) : Judged := (r.outcome, r.cause, r.other)

theorem pullRound_other (t : Core.Time) (row : Row) (d : ReviewDecision) (pr? : Option PullRequest) (own : Bool) :
    (pullRound t row d pr? own).other = 0 := by
  unfold pullRound
  simp only [Id.run, pure]
  repeat' split
  all_goals rfl

theorem judged_pull (t : Core.Time) (row : Row) (d : ReviewDecision) (pr? : Option PullRequest) (own : Bool) :
    judged (pullRound t row d pr? own) = ((pullRule t row d pr? own).1, (pullRule t row d pr? own).2, 0) := by
  unfold judged
  rw [← pullRound_rule, pullRound_other]

private def ownRound (s : State) (T : Task) (row : Row) (t : Core.Time) : Round :=
  let pr := if s.pullRequest.state != "" && taskOwnsApproval T s.pullRequest then some s.pullRequest else none
  let r := pullRound t row row.decision pr true
  if s.pullRequest.state == "" && standing T == StepPhase && completionApproves row row.commit then
    { r with outcome := .roundApproved } else r

private theorem judged_own (s : State) (T : Task) (row : Row) (t : Core.Time) :
    judged (ownRound s T row t) = ownRule s T row t := by
  unfold ownRound ownRule
  dsimp only
  have hs :
      (s.pullRequest.state != "" && taskOwnsApproval T s.pullRequest) = true ↔
      s.pullRequest.state ≠ "" ∧ taskOwnsApproval T s.pullRequest = true := by
    simp only [Bool.and_eq_true, bne_iff_ne]
  have hpr := propext hs
  simp only [hpr]
  by_cases h : ApprovesWithoutPull s T row
  · rw [if_pos ((approvesWithoutPull_iff s T row).mpr h), if_pos h]
    exact congrArg (fun r : Judged => (RoundOutcome.roundApproved, r.2))
      (judged_pull t row row.decision _ true)
  · rw [if_neg (fun hp => h ((approvesWithoutPull_iff s T row).mp hp)), if_neg h]
    exact judged_pull t row row.decision _ true

theorem pullRule_settled (t : Core.Time) (row : Row) (d : ReviewDecision) (pr? : Option PullRequest) (own : Bool)
    (h : (pullRule t row d pr? own).1 ≠ .roundStuck) : (pullRule t row d pr? own).2 = .stuckNone := by
  unfold pullRule at h ⊢
  repeat' split at h
  all_goals first | rfl | (repeat' split) <;> first | rfl | exact absurd rfl h

theorem judged_linked (t : Core.Time) (row : Row) (entry : Run) (links : List PullRequest)
    (index : Nat) (current : Round) :
    judged (linkedRounds t row entry links index current) =
      linkedRules t row entry links index (judged current) := by
  induction links generalizing index current with
  | nil => rfl
  | cons pr rest ih =>
    unfold linkedRounds linkedRules
    split
    · let r := pullRound t row (linkedRoundDecision row entry pr) (some pr) false
      let next := { r with other := index }
      have projected : (r.outcome, r.cause) =
          pullRule t row (linkedRoundDecision row entry pr) (some pr) false :=
        pullRound_rule _ _ _ _ _
      rw [← projected]
      change judged (if next.outcome == .roundRejected then next
        else linkedRounds t row entry rest (index + 1) (chooseLinkedRound current next)) =
        (if next.outcome == .roundRejected then judged next else
          linkedRules t row entry rest (index + 1)
            (if next.outcome == .roundStuck && current.outcome != .roundStuck ||
                next.outcome == .roundOpen && current.outcome == .roundApproved
              then judged next else judged current))
      split
      · rfl
      · rw [ih]
        unfold chooseLinkedRound
        split <;> rename_i h <;> simp only [h, ↓reduceIte] <;> rfl
    · exact ih _ _

/-- Own and linked outcomes combine only after each decision has passed its provenance check. -/
theorem reviewRound_rule (s : State) (T : Task) (row : Row) (t : Core.Time) :
    judged (reviewRound s T row t) = roundRule s T row t := by
  unfold reviewRound roundRule
  have h := show (roundStands T && reviewRerunDecisionCurrent s T row) = true ↔
      (RoundStands T ∧ CurrentRerunDecision s T row) by
    simp only [Bool.and_eq_true, roundStands_iff, reviewRerunDecisionCurrent_iff]
  by_cases hs : RoundStands T ∧ CurrentRerunDecision s T row
  · have h' : (!roundStands T || !reviewRerunDecisionCurrent s T row) = false := by
      have both := h.mpr hs
      simp only [Bool.and_eq_true] at both
      simp [both.1, both.2]
    simp only [h', hs, ↓reduceIte, Bool.false_eq_true, not_true_eq_false]
    let own := ownRound s T row t
    let initial := ownRule s T row t
    have proj : judged own = initial := judged_own s T row t
    have outcome : own.outcome = initial.1 := congrArg Prod.fst proj
    change judged (if own.outcome == .roundRejected || !worksLinks T then own else _) =
      (if initial.1 == .roundRejected || !worksLinks T then initial else _)
    by_cases left : (own.outcome == .roundRejected || !worksLinks T) = true
    · have right : (initial.1 == .roundRejected || !worksLinks T) = true := outcome ▸ left
      rw [if_pos left, if_pos right]
      exact proj
    · have right : ¬ (initial.1 == .roundRejected || !worksLinks T) = true := outcome ▸ left
      rw [if_neg left, if_neg right, judged_linked]
      let entry := (entryRun s.runs T.id row.place row.role).1
      change linkedRules t row entry s.linked 1 (judged own) = linkedRules t row entry s.linked 1 initial
      rw [proj]
  · have h' : (!roundStands T || !reviewRerunDecisionCurrent s T row) = true := by
      cases ha : roundStands T <;> cases hb : reviewRerunDecisionCurrent s T row <;>
        simp_all
    simp [hs, h', Id.run, pure] <;> rfl

theorem roundRule_outcome (s : State) (T : Task) (row : Row) (t : Core.Time) :
    (roundRule s T row t).1 = (reviewRound s T row t).outcome := by
  rw [← reviewRound_rule]; rfl

theorem roundRule_cause (s : State) (T : Task) (row : Row) (t : Core.Time) :
    (roundRule s T row t).2.1 = (reviewRound s T row t).cause := by
  rw [← reviewRound_rule]; rfl

theorem roundRule_other (s : State) (T : Task) (row : Row) (t : Core.Time) :
    (roundRule s T row t).2.2 = (reviewRound s T row t).other := by
  rw [← reviewRound_rule]; rfl

def InRound (pr : PullRequest) : Prop := pr.state = PullRequestOpen ∧ pr.draft = false

private theorem linkedRules_member (t : Core.Time) (row : Row) (entry : Run) :
    ∀ (prs : List PullRequest) (i : Nat) (current : Judged),
      (linkedRules t row entry prs i current).2.2 = current.2.2 ∨
        ∃ k, (linkedRules t row entry prs i current).2.2 = i + k ∧ InRound (prs.getD k default) := by
  intro prs
  induction prs with
  | nil => exact fun _ _ => Or.inl rfl
  | cons pr rest ih =>
    intro i current
    simp only [linkedRules]
    split
    · rename_i active
      have hm : InRound pr := by
        simpa only [InRound, linkedInRound, Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] using active
      split
      · exact Or.inr ⟨0, by simp, hm⟩
      · rcases ih (i + 1) _ with h | ⟨k, hk, hmem⟩
        · rw [h]
          split
          · exact Or.inr ⟨0, by simp, hm⟩
          · exact Or.inl rfl
        · exact Or.inr ⟨k + 1, by rw [hk]; omega, by simpa using hmem⟩
    · rcases ih (i + 1) current with h | ⟨k, hk, hmem⟩
      · exact Or.inl h
      · exact Or.inr ⟨k + 1, by rw [hk]; omega, by simpa using hmem⟩

/-- A nonzero linked result names an open, non-draft pull request in the round. -/
theorem round_names_a_member (s : State) (T : Task) (row : Row) (t : Core.Time) (n : Nat)
    (h : (reviewRound s T row t).other = n + 1) : InRound (s.linked.getD n default) := by
  rw [← roundRule_other] at h
  by_cases hs : RoundStands T ∧ CurrentRerunDecision s T row
  · let entry := (entryRun s.runs T.id row.place row.role).1
    let initial := ownRule s T row t
    have ho : (if (initial.1 == .roundRejected || !worksLinks T) = true then initial
        else linkedRules t row entry s.linked 1 initial).2.2 = n + 1 := by
      simpa only [roundRule, if_neg (not_not_intro hs)] using h
    by_cases hstop : (initial.1 == .roundRejected || !worksLinks T) = true
    · rw [if_pos hstop] at ho
      simp [initial, ownRule] at ho
    · rw [if_neg hstop] at ho
      rcases linkedRules_member t row entry s.linked 1 initial with hc | ⟨k, hk, hmem⟩
      · rw [ho] at hc
        simp [initial, ownRule] at hc
      · have : k = n := by omega
        subst k
        exact hmem
  · simp [roundRule, hs] at h

theorem copy_outcome {s : State} {T : Task} {row : Row} {t : Core.Time} {o : RoundOutcome}
    (h : (roundRule s T row t).1 = o) : (reviewRound s T row t).outcome = o := by
  rw [← roundRule_outcome]; exact h

theorem rule_outcome {s : State} {T : Task} {row : Row} {t : Core.Time} {o : RoundOutcome}
    (h : (reviewRound s T row t).outcome = o) : (roundRule s T row t).1 = o := by
  rw [roundRule_outcome]; exact h

theorem copy_cause {s : State} {T : Task} {row : Row} {t : Core.Time} {c : StuckCause}
    (h : (roundRule s T row t).2.1 = c) : (reviewRound s T row t).cause = c := by
  rw [← roundRule_cause]; exact h

theorem copy_other {s : State} {T : Task} {row : Row} {t : Core.Time} {n : Nat}
    (h : (roundRule s T row t).2.2 = n) : (reviewRound s T row t).other = n := by
  rw [← roundRule_other]; exact h

/-! ## Drafts are not round members -/
/-- Two lists of linked pull requests that differ only where both hold a draft. -/
def DraftsOnly : List PullRequest → List PullRequest → Prop
  | [], [] => True
  | a :: L, b :: L' => (a = b ∨ a.draft = true ∧ b.draft = true) ∧ DraftsOnly L L'
  | _, _ => False

/-- Over a round function: two states whose linked pull requests differ only where both hold a draft come to the
same round, every field of it. -/
def DraftsDecideNothing (round : State → Task → Row → Core.Time → Round) : Prop :=
  ∀ (s : State) (T : Task) (row : Row) (t : Core.Time) (L' : List PullRequest), DraftsOnly s.linked L' →
    round { s with linked := L' } T row t = round s T row t

/-- Over a round function: where every linked pull request is a draft, the round is the round with none. -/
def DraftsAloneJudgeNothing (round : State → Task → Row → Core.Time → Round) : Prop :=
  ∀ (s : State) (T : Task) (row : Row) (t : Core.Time), (∀ pr ∈ s.linked, pr.draft = true) →
    round s T row t = round { s with linked := [] } T row t

private theorem linkedRounds_drafts (t : Core.Time) (row : Row) (entry : Run) :
    ∀ {L L' : List PullRequest}, DraftsOnly L L' →
      ∀ index current, linkedRounds t row entry L index current = linkedRounds t row entry L' index current
  | [], [], _, _, _ => rfl
  | [], _ :: _, h, _, _ => False.elim h
  | _ :: _, [], h, _, _ => False.elim h
  | a :: L, b :: L', h, index, current => by
    obtain ⟨ha | ⟨hd, hd'⟩, tail⟩ := h
    · subst b
      simp only [linkedRounds]
      split
      · split
        · rfl
        · exact linkedRounds_drafts t row entry tail _ _
      · exact linkedRounds_drafts t row entry tail _ _
    · simp only [linkedRounds, linkedInRound, hd, hd', Bool.not_true, Bool.and_false,
        Bool.false_eq_true, ↓reduceIte]
      exact linkedRounds_drafts t row entry tail _ _

private theorem linkedRounds_inactive (t : Core.Time) (row : Row) (entry : Run) :
    ∀ (L : List PullRequest), (∀ p ∈ L, linkedInRound p = false) →
      ∀ index current, linkedRounds t row entry L index current = current
  | [], _, _, _ => rfl
  | p :: L, h, index, current => by
    simp only [linkedRounds, h p (List.mem_cons_self ..), Bool.false_eq_true, ↓reduceIte]
    exact linkedRounds_inactive t row entry L (fun q hq => h q (List.mem_cons_of_mem _ hq)) _ _

theorem drafts_decide_nothing : DraftsDecideNothing reviewRound := by
  intro s T row t L' h
  let own := ownRound s T row t
  let entry := (entryRun s.runs T.id row.place row.role).1
  let blocked := !roundStands T || !reviewRerunDecisionCurrent s T row
  let stops := own.outcome == .roundRejected || !worksLinks T
  change (if blocked then default else if stops then own else linkedRounds t row entry L' 1 own) =
    (if blocked then default else if stops then own else linkedRounds t row entry s.linked 1 own)
  rw [linkedRounds_drafts _ _ _ h]

theorem drafts_alone_judge_nothing : DraftsAloneJudgeNothing reviewRound := by
  intro s T row t h
  let own := ownRound s T row t
  let entry := (entryRun s.runs T.id row.place row.role).1
  let blocked := !roundStands T || !reviewRerunDecisionCurrent s T row
  let stops := own.outcome == .roundRejected || !worksLinks T
  change (if blocked then default else if stops then own else linkedRounds t row entry s.linked 1 own) =
    (if blocked then default else if stops then own else own)
  rw [linkedRounds_inactive _ _ _ _ (fun pr hm => by simp [linkedInRound, h pr hm])]

theorem round_names_only_own (s : State) (T : Task) (row : Row) (t : Core.Time)
    (inactive : ∀ pr ∈ s.linked, linkedInRound pr = false) :
    (reviewRound s T row t).other = 0 := by
  let own := ownRound s T row t
  let entry := (entryRun s.runs T.id row.place row.role).1
  let blocked := !roundStands T || !reviewRerunDecisionCurrent s T row
  let stops := own.outcome == .roundRejected || !worksLinks T
  change (if blocked then default else if stops then own else linkedRounds t row entry s.linked 1 own).other = 0
  rw [linkedRounds_inactive _ _ _ _ inactive]
  simp only [ite_self]
  split
  · rfl
  · have h := congrArg (fun r : Judged => r.2.2) (judged_own s T row t)
    exact h

/-- A configured review can approve without an issue pull request, but not while verification holds it. -/
example :
    let line : List LineStep := [{ (default : LineStep) with phase := StepPhase, role := "auditor", type := TypeReview }]
    let T : Task := { (default : Task) with id := "a", «at» := 1, state := TaskRunning, line }
    let decision : ReviewDecision := { (default : ReviewDecision) with state := DecisionApproved, head := "h2", entry := 1 }
    let row : Row := {
      (default : Row) with task := "a", role := "auditor", place := 1,
        completed := 100, commit := "h2", verdict := VerdictPass, decision }
    (roundRule default T row 200).1 = .roundApproved ∧
      (roundRule default { T with wait := WaitVerifying } row 200).1 = .roundOpen := by
  decide +kernel

/-- info: 'Workflow.RoundRules.mergeOutcomeOf_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mergeOutcomeOf_eq
/-- info: 'Workflow.RoundRules.pullRound_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullRound_rule
/-- info: 'Workflow.RoundRules.reviewRound_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reviewRound_rule

end Workflow.RoundRules
