import Cores.Workflow.Review

/-!
# The review round, read from doc.go

doc.go "The review round" (lines 706-733) states how the round of a task at reviewing is judged: one pull request's
round with its decision, the round over the issue's own pull request and the open ones of `Linked` that merge in the
round (no linked draft, the engine's `mergesInRound`, LEGION 2026-12-17 23:05Z), and the merge state at the time. This
module states each from those words (`mergeAt`, `pullRule`, `roundRule`) and proves the copy's
`mergeOutcomeOf`, `pullRound` and `reviewRound` classify as they say (`mergeOutcomeOf_eq`, `pullRound_rule`,
`reviewRound_rule`), so the case predicates of `valid_report_advances` read the rule rather than the copy.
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

/-- doc.go line 709: the reviewer's row is completed where it holds a Commit or a Record. -/
def Completed (row : Row) : Prop := row.commit ≠ "" ∨ row.record ≠ ""

instance (row : Row) : Decidable (Completed row) := by unfold Completed; infer_instance

/-- doc.go lines 717-718 and 725: a push the pull request holds that leaves its head or names none it replaced, a
deletion aside, is code on its way. -/
def CodeOnItsWay (pr : PullRequest) : Prop :=
  ∃ p ∈ pr.pushes, p.sha ≠ noCommit ∧ (p.before = "" ∨ p.before = pr.head)

instance (pr : PullRequest) : Decidable (CodeOnItsWay pr) := by unfold CodeOnItsWay; infer_instance

/-- INFRA-3570 R13 and R27 (S3): the approval of `head` was carried to the pull request's head by forward merges of
main and stands there (R27: "A forward merge of main (R13) is no change of the task's work ... and no testing or review
round starts again for it"). -/
def CarriedTo (pr : PullRequest) (head : String) : Prop :=
  pr.approval.head = head ∧ pr.approval.state = "" ∧ pr.approval.«at» = pr.head

/-- INFRA-3570 R13 (S3): the approval of `head` ended ("It ends at a force-push or a rebase, a change of the base
branch, a dismissal or a request for changes, and a commit by the agent that approved"). -/
def Ended (pr : PullRequest) (head : String) : Prop :=
  pr.approval.head = head ∧ pr.approval.state = ApprovalEnded

/-- INFRA-3570 R13 (S3): the approval of `head` waits for the comparison of a forward merge to the pull request's head
("The approval reads pending while the comparison of a forward merge runs"). -/
def Pending (pr : PullRequest) (head : String) : Prop :=
  pr.approval.head = head ∧ pr.approval.state = ApprovalPending ∧ pr.approval.«at» = pr.head

/-- doc.go lines 717-718, with S3's carry (INFRA-3570 spec v109, R27; R13): an approval of `head` stands where it did
not end, `head` is the pull request's head or was carried to it, and no code is on its way. -/
def Stands (pr : PullRequest) (head : String) : Prop :=
  head ≠ "" ∧ ¬ Ended pr head ∧ (head = pr.head ∨ CarriedTo pr head) ∧ ¬ CodeOnItsWay pr

instance (pr : PullRequest) (head : String) : Decidable (Stands pr head) := by
  unfold Stands Ended CarriedTo; infer_instance

/-- doc.go line 725, with S3's pending comparison (R13): an approval of `head` is set aside where it does not stand,
no code is on its way, and no comparison of a forward merge to the head is on its way. -/
def SetAside (pr : PullRequest) (head : String) : Prop :=
  head ≠ "" ∧ ¬ Stands pr head ∧ ¬ CodeOnItsWay pr ∧ ¬ Pending pr head

instance (pr : PullRequest) (head : String) : Decidable (SetAside pr head) := by
  unfold SetAside Pending; infer_instance

/-- doc.go line 722: a confirmed conflict, the conflicting head the pull request's head. -/
def ConflictConfirmed (pr : PullRequest) : Prop := pr.conflictingHead ≠ "" ∧ pr.conflictingHead = pr.head

instance (pr : PullRequest) : Decidable (ConflictConfirmed pr) := by unfold ConflictConfirmed; infer_instance

/-- doc.go lines 720-722: an open pull request's standing approval waits on GitHub's merge state, read at StateReadAt,
where that state does not end the round and no conflict is confirmed. -/
def WaitsOnMergeState (d : ReviewDecision) (pr : PullRequest) : Prop :=
  pr.state = PullRequestOpen ∧ d.state = DecisionApproved ∧ Stands pr d.head ∧
    mergeAt pr pr.stateReadAt ≠ .mergeEndsRound ∧ ¬ ConflictConfirmed pr

instance (d : ReviewDecision) (pr : PullRequest) : Decidable (WaitsOnMergeState d pr) := by
  unfold WaitsOnMergeState; infer_instance

/-- doc.go lines 714-725, one pull request's round at time `t` on the reviewer's row `row`, with decision `d`; `own`
where it is the issue's own pull request. Its outcome, and where stuck, its cause. -/
def pullRule (t : Core.Time) (row : Row) (d : ReviewDecision) (pr? : Option PullRequest) (own : Bool) :
    RoundOutcome × StuckCause :=
  if d.state = DecisionChangesRequested then (.roundRejected, .stuckNone)
  else match pr? with
  | none => (.roundOpen, .stuckNone)
  | some pr =>
    if d.state = DecisionApproved ∧ Stands pr d.head then
      if d.person = true ∧ ¬ Completed row then (.roundOpen, .stuckNone)
      else if d.person = true ∧ own = true ∧ row.commit ≠ d.head then (.roundStuck, .stuckApprovedOtherCode)
      else if pr.state = PullRequestClosed then (.roundOpen, .stuckNone)
      else if pr.state = PullRequestMerged then (.roundApproved, .stuckNone)
      else if ¬ WaitsOnMergeState d pr then (.roundApproved, .stuckNone)
      else if (mergeAt pr t).told = true then (.roundStuck, .stuckMergeState)
      else (.roundOpen, .stuckNone)
    else if ¬ Completed row then (.roundOpen, .stuckNone)
    else if d.state = "" then (.roundStuck, .stuckUndecided)
    else if SetAside pr d.head then (.roundStuck, .stuckApprovedOtherCode)
    else (.roundOpen, .stuckNone)

theorem codeOnItsWay_iff (pr : PullRequest) : codeOnItsWay pr = true ↔ CodeOnItsWay pr := by
  unfold codeOnItsWay CodeOnItsWay
  simp [List.any_eq_true, Bool.and_eq_true, bne_iff_ne, Bool.or_eq_true, beq_iff_eq]

theorem approvalStands_iff (pr : PullRequest) (h : String) : approvalStands pr h = true ↔ Stands pr h := by
  unfold approvalStands Stands approvalEnded carriedTo Ended CarriedTo
  rw [← codeOnItsWay_iff]
  simp [Bool.and_eq_true, bne_iff_ne, beq_iff_eq, and_assoc, Decidable.imp_iff_not_or]

theorem approvalSetAside_iff (pr : PullRequest) (h : String) : approvalSetAside pr h = true ↔ SetAside pr h := by
  unfold approvalSetAside SetAside approvalPending Pending
  rw [← codeOnItsWay_iff, ← approvalStands_iff]
  simp [Bool.and_eq_true, bne_iff_ne, and_assoc, Decidable.imp_iff_not_or, or_assoc]

theorem roundWaits_iff (d : ReviewDecision) (pr : PullRequest) :
    roundWaitsOnMergeState d pr = true ↔ WaitsOnMergeState d pr := by
  unfold roundWaitsOnMergeState WaitsOnMergeState conflictRound ConflictConfirmed
  rw [mergeOutcomeOf_eq, ← approvalStands_iff]
  simp only [Bool.and_eq_true, bne_iff_ne, beq_iff_eq, Bool.not_eq_true', Bool.or_eq_true, ne_eq, and_assoc,
    Bool.not_and]
  constructor
  · rintro ⟨h1, h2, h3, h4, h5⟩
    exact ⟨h1, h2, h3, h4, fun ⟨a, b⟩ => by rcases h5 with h5 | h5 <;> simp_all⟩
  · rintro ⟨h1, h2, h3, h4, h5⟩
    refine ⟨h1, h2, h3, h4, ?_⟩
    by_cases a : pr.conflictingHead = ""
    · exact Or.inl (by simp [a])
    · exact Or.inr (by simpa using fun b => h5 ⟨a, b⟩)

theorem pullRound_rule (t : Core.Time) (row : Row) (d : ReviewDecision) (pr? : Option PullRequest) (own : Bool) :
    ((pullRound t row d pr? own).outcome, (pullRound t row d pr? own).cause) = pullRule t row d pr? own := by
  unfold pullRound pullRule
  simp only [Id.run, pure]
  by_cases h1 : d.state = DecisionChangesRequested
  · simp [h1]; rfl
  have h1' : (d.state == DecisionChangesRequested) = false := by simpa using h1
  rw [ite_f h1]
  simp only [h1', Bool.false_eq_true, ite_false]
  cases pr? with
  | none => rfl
  | some pr =>
    dsimp only
    have hA : (d.state == DecisionApproved && approvalStands pr d.head) = true ↔
        (d.state = DecisionApproved ∧ Stands pr d.head) := by
      rw [Bool.and_eq_true, beq_iff_eq, approvalStands_iff]
    have hC : (!(row.commit != "" || row.record != "")) = true ↔ ¬ Completed row := by
      unfold Completed; simp
    have hO : (own && row.commit != d.head) = true ↔ (own = true ∧ row.commit ≠ d.head) := by simp
    have hW : (!roundWaitsOnMergeState d pr) = true ↔ ¬ WaitsOnMergeState d pr := by
      rw [← roundWaits_iff]; simp
    have hT : (!(mergeOutcomeOf pr t).told) = true ↔ ¬ (mergeAt pr t).told = true := by
      rw [mergeOutcomeOf_eq]; simp
    have hS : approvalSetAside pr d.head = true ↔ SetAside pr d.head := approvalSetAside_iff pr d.head
    have hE : (d.state == "") = true ↔ d.state = "" := beq_iff_eq
    have hCl : (pr.state == PullRequestClosed) = true ↔ pr.state = PullRequestClosed := beq_iff_eq
    have hM : (pr.state == PullRequestMerged) = true ↔ pr.state = PullRequestMerged := beq_iff_eq
    simp only [hA, hC, hO, hW, hT, hS, hE, hCl, hM]
    by_cases a : d.state = DecisionApproved ∧ Stands pr d.head
    · rw [ite_t a, ite_t a]
      by_cases p : d.person = true
      · simp only [p, true_and, ite_true]
        by_cases c : Completed row
        · simp only [c, not_true_eq_false, ite_false]
          by_cases o : own = true ∧ row.commit ≠ d.head
          · rw [ite_t o, ite_t o]
          · rw [ite_f o, ite_f o]
            repeat' split
            all_goals first | rfl | (exfalso; simp_all)
        · simp only [c, not_false_eq_true, ite_true]
          rfl
      · simp only [p, Bool.false_eq_true, false_and, ite_false]
        repeat' split
        all_goals first | rfl | (exfalso; simp_all)
    · rw [ite_f a, ite_f a]
      repeat' split
      all_goals first | rfl | (exfalso; simp_all)

/-! ## The round of a task -/

/-- doc.go line 711: `T` works the issue's links where its line holds the merge, or it is the one task of a run with
no plan rows, which has no id. -/
def WorksLinks (T : Task) : Prop := T.id = "" ∨ ∃ step ∈ T.line, step.phase = Merging

instance (T : Task) : Decidable (WorksLinks T) := by unfold WorksLinks; infer_instance

/-- A pull request's round as the round of `T` reads it: its outcome, where stuck its cause, and which pull request it
is, 0 the issue's own and `i + 1` the one at index `i` of `Linked`. -/
abbrev Judged := RoundOutcome × StuckCause × Nat

/-- A linked pull request merges in the round where it is open and not a draft: the engine's `mergesInRound` leaves a
linked draft out of the round (`workflow/review.go`, LEGION 2026-12-17 23:05Z), so a draft neither blocks nor decides
it. -/
def InRound (pr : PullRequest) : Prop := pr.state = PullRequestOpen ∧ pr.draft = false

instance (pr : PullRequest) : Decidable (InRound pr) := by unfold InRound; infer_instance

/-- The rounds of the pull requests of `prs` that merge in the round, the first at index `i` of `Linked`. -/
def linkedRounds (t : Core.Time) (row : Row) : List PullRequest → Nat → List Judged
  | [], _ => []
  | pr :: prs, i =>
    if InRound pr then
      ((pullRule t row pr.decision (some pr) false).1, (pullRule t row pr.decision (some pr) false).2, i + 1) ::
        linkedRounds t row prs (i + 1)
    else linkedRounds t row prs (i + 1)

/-- doc.go lines 709-711: the rounds the round of `T` is judged on: the issue's own pull request first, then, where
`T` works the issue's links, each one of `Linked` that merges in the round (`InRound`). -/
def pullRounds (s : State) (T : Task) (row : Row) (t : Core.Time) : List Judged :=
  let own := pullRule t row row.decision (if s.pullRequest.state ≠ "" then some s.pullRequest else none) true
  (own.1, own.2, 0) :: (if WorksLinks T then linkedRounds t row s.linked 0 else [])

/-- doc.go lines 712-713 over the rounds `xs`: a request for changes on any rejects; else a round stuck on any, the
first, is stuck; else an open one keeps it open; else it is approved. -/
def pick (xs : List Judged) : Judged :=
  match xs.find? (fun x => decide (x.1 = .roundRejected)) with
  | some x => x
  | none =>
    match xs.find? (fun x => decide (x.1 = .roundStuck)) with
    | some x => x
    | none =>
      match xs.find? (fun x => decide (x.1 = .roundOpen)) with
      | some x => x
      | none => (.roundApproved, .stuckNone, 0)

/-- doc.go lines 708-713, the round of `T` at time `t` on the reviewer's row `row`: open unless `T`'s round stands,
else picked from the rounds of its pull requests, with the cause and pull request it takes it from. Since S3 the round
stands at the review step, or at its rerun while the task waits at its merge (LEGION, 2026-12-17 23:31Z, point 2:
"a rerun with no deciding review is stuck, told once"). -/
def RoundStands (T : Task) : Prop :=
  standing T = Reviewing ∨ standing T = Merging ∧ T.reruns.head? = some (rolePlace T Reviewer)

instance (T : Task) : Decidable (RoundStands T) := by unfold RoundStands; infer_instance

theorem roundStands_iff (T : Task) : roundStands T = true ↔ RoundStands T := by
  unfold roundStands reviewRerun RoundStands
  simp [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq]

def roundRule (s : State) (T : Task) (row : Row) (t : Core.Time) : Judged :=
  if ¬ RoundStands T then (.roundOpen, .stuckNone, 0) else pick (pullRounds s T row t)

/-- The copy's loop keeps a running round and takes a pull request's in its place where it is stuck and the running one
is not, or open and the running one approved. -/
def keep (r x : Judged) : Judged :=
  if x.1 = .roundStuck ∧ r.1 ≠ .roundStuck ∨ x.1 = .roundOpen ∧ r.1 = .roundApproved then x else r

/-- The round a list of rounds with no rejected one gives by doc.go line 713. -/
def firstOf (r : Judged) (xs : List Judged) : Judged :=
  match (r :: xs).find? (fun x => decide (x.1 = .roundStuck)) with
  | some x => x
  | none =>
    match (r :: xs).find? (fun x => decide (x.1 = .roundOpen)) with
    | some x => x
    | none => r

theorem firstOf_nil (r : Judged) : firstOf r [] = r := by
  unfold firstOf
  simp only [List.find?_cons, List.find?_nil]
  by_cases h1 : r.1 = .roundStuck
  · simp [h1]
  · by_cases h2 : r.1 = .roundOpen
    · simp [h2]
    · simp [h1, h2]

theorem keep_fold : ∀ (xs : List Judged) (r : Judged), r.1 ≠ .roundRejected →
    (∀ x ∈ xs, x.1 ≠ .roundRejected) → xs.foldl keep r = firstOf r xs
  | [], r, _, _ => (firstOf_nil r).symm
  | x :: xs, r, hr, hx => by
    have hx0 : x.1 ≠ .roundRejected := hx x List.mem_cons_self
    have hk : (keep r x).1 ≠ .roundRejected := by
      unfold keep; split
      · exact hx0
      · exact hr
    rw [List.foldl_cons, keep_fold xs (keep r x) hk (fun y hy => hx y (List.mem_cons_of_mem _ hy))]
    unfold firstOf keep
    rcases hr1 : r.1 with _ | _ | _ | _ <;> rcases hx1 : x.1 with _ | _ | _ | _ <;> simp_all

theorem pick_rejected (x : Judged) (xs : List Judged) (h : x.1 = .roundRejected) : pick (x :: xs) = x := by
  unfold pick
  simp [h]

theorem pick_linked (x y : Judged) (xs : List Judged) (h : x.1 ≠ .roundRejected)
    (hy : xs.find? (fun x => decide (x.1 = .roundRejected)) = some y) : pick (x :: xs) = y := by
  unfold pick
  simp [h, hy]

theorem pick_firstOf (x : Judged) (xs : List Judged) (h : x.1 ≠ .roundRejected)
    (hxs : xs.find? (fun x => decide (x.1 = .roundRejected)) = none)
    (ha : x.1 = .roundApproved → x = (.roundApproved, .stuckNone, 0)) : pick (x :: xs) = firstOf x xs := by
  obtain ⟨a, b, c⟩ := x
  cases a
  · simp [pick, firstOf, hxs]
  · obtain ⟨rfl, rfl⟩ : b = .stuckNone ∧ c = 0 := by simpa using ha rfl
    simp [pick, firstOf, hxs]
  · exact absurd rfl h
  · simp [pick, firstOf, hxs]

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

theorem pullRule_settled (t : Core.Time) (row : Row) (d : ReviewDecision) (pr? : Option PullRequest) (own : Bool)
    (h : (pullRule t row d pr? own).1 ≠ .roundStuck) : (pullRule t row d pr? own).2 = .stuckNone := by
  unfold pullRule at h ⊢
  repeat' split at h
  all_goals first | rfl | (repeat' split) <;> first | rfl | exact absurd rfl h

theorem worksLinks_iff (T : Task) : worksLinks T = true ↔ WorksLinks T := by
  unfold worksLinks WorksLinks
  simp [List.any_eq_true, beq_iff_eq]

/-- The copy's test of a linked pull request it passes over: not open, or a draft (`mergesInRound`). -/
theorem leftOut_iff (pr : PullRequest) :
    (pr.state != PullRequestOpen || !mergesInRound pr false) = true ↔ ¬ InRound pr := by
  unfold InRound mergesInRound
  cases pr.draft <;> simp

/-- The copy's loop body over `Linked`, stepped on a running round with no rejected one found: a pull request that
does not merge in the round is passed over. -/
abbrev BodySteps (t : Core.Time) (row : Row)
    (body : PullRequest → Option Round × Round × Nat → Id (ForInStep (Option Round × Round × Nat))) : Prop :=
  ∀ pr r i, body pr (none, r, i) =
      if (pr.state != PullRequestOpen || !mergesInRound pr false) = true then .yield (none, r, i + 1)
      else if (pullRound t row pr.decision (some pr) false).outcome = .roundRejected then
        .done (some { pullRound t row pr.decision (some pr) false with other := i + 1 }, r, i)
      else if (pullRound t row pr.decision (some pr) false).outcome = .roundStuck ∧ r.outcome ≠ .roundStuck ∨
          (pullRound t row pr.decision (some pr) false).outcome = .roundOpen ∧ r.outcome = .roundApproved then
        .yield (none, { pullRound t row pr.decision (some pr) false with other := i + 1 }, i + 1)
      else .yield (none, r, i + 1)

theorem loop_none (t : Core.Time) (row : Row)
    (body : PullRequest → Option Round × Round × Nat → Id (ForInStep (Option Round × Round × Nat)))
    (hb : BodySteps t row body) :
    ∀ (L : List PullRequest) (r : Round) (i : Nat), (∀ x ∈ linkedRounds t row L i, x.1 ≠ .roundRejected) →
      (forIn L (none, r, i) body : Id _).1 = none ∧
        judged (forIn L (none, r, i) body : Id _).2.1 = (linkedRounds t row L i).foldl keep (judged r)
  | [], r, i, _ => ⟨rfl, rfl⟩
  | pr :: L, r, i, hn => by
    rw [List.forIn_cons, hb]
    have hp := pullRound_rule t row pr.decision (some pr) false
    by_cases ho : InRound pr
    · have hn' := hn ((pullRule t row pr.decision (some pr) false).1, (pullRule t row pr.decision (some pr) false).2,
        i + 1) (by simp [linkedRounds, ho])
      have hnr : ¬ (pullRound t row pr.decision (some pr) false).outcome = .roundRejected := by
        intro h; apply hn'; rw [← hp]; exact h
      have hrest : ∀ x ∈ linkedRounds t row L (i + 1), x.1 ≠ .roundRejected := fun x hx =>
        hn x (by simp [linkedRounds, ho, hx])
      rw [ite_f (fun h => (leftOut_iff pr).mp h ho), ite_f hnr]
      simp only [linkedRounds, ho, ite_true, List.foldl_cons]
      split
      · rename_i hc
        obtain ⟨h1, h2⟩ := loop_none t row body hb L _ (i + 1) hrest
        refine ⟨h1, h2.trans ?_⟩
        congr 1
        unfold keep judged
        rw [← hp]
        simp only [hc, ite_true]
      · rename_i hc
        obtain ⟨h1, h2⟩ := loop_none t row body hb L r (i + 1) hrest
        refine ⟨h1, h2.trans ?_⟩
        congr 1
        unfold keep judged
        rw [← hp]
        simp only [hc, ite_false]
    · rw [ite_t ((leftOut_iff pr).mpr ho)]
      have hrest : ∀ x ∈ linkedRounds t row L (i + 1), x.1 ≠ .roundRejected := fun x hx =>
        hn x (by simp [linkedRounds, ho, hx])
      simp only [linkedRounds, ho, ite_false]
      exact loop_none t row body hb L r (i + 1) hrest

theorem loop_some (t : Core.Time) (row : Row)
    (body : PullRequest → Option Round × Round × Nat → Id (ForInStep (Option Round × Round × Nat)))
    (hb : BodySteps t row body) :
    ∀ (L : List PullRequest) (r : Round) (i : Nat) (x : Judged),
      (linkedRounds t row L i).find? (fun x => decide (x.1 = .roundRejected)) = some x →
      ∃ o, (forIn L (none, r, i) body : Id _).1 = some o ∧ judged o = x
  | [], _, _, _, h => by simp [linkedRounds] at h
  | pr :: L, r, i, x, h => by
    rw [List.forIn_cons, hb]
    have hp := pullRound_rule t row pr.decision (some pr) false
    by_cases ho : InRound pr
    · rw [ite_f (fun h => (leftOut_iff pr).mp h ho)]
      simp only [linkedRounds, ho, ite_true, List.find?_cons] at h
      by_cases hr : (pullRound t row pr.decision (some pr) false).outcome = .roundRejected
      · rw [ite_t hr]
        have hr' : (pullRule t row pr.decision (some pr) false).1 = .roundRejected := by rw [← hp]; exact hr
        simp only [hr', decide_true] at h
        refine ⟨_, rfl, ?_⟩
        rw [← Option.some_inj.mp h]
        unfold judged
        rw [← hr', ← hp]
      · rw [ite_f hr]
        have hr' : ¬ (pullRule t row pr.decision (some pr) false).1 = .roundRejected := by rw [← hp]; exact hr
        simp only [hr', decide_false] at h
        split
        · exact loop_some t row body hb L _ (i + 1) x h
        · exact loop_some t row body hb L r (i + 1) x h
    · rw [ite_t ((leftOut_iff pr).mpr ho)]
      simp only [linkedRounds, ho, ite_false] at h
      exact loop_some t row body hb L r (i + 1) x h

theorem loop_none_fst (t : Core.Time) (row : Row)
    (body : PullRequest → Option Round × Round × Nat → Id (ForInStep (Option Round × Round × Nat)))
    (hb : BodySteps t row body) (L : List PullRequest) (r : Round) (i : Nat)
    (hn : ∀ x ∈ linkedRounds t row L i, x.1 ≠ .roundRejected) {o : Round}
    (heq : (forIn L (none, r, i) body : Id _).1 = some o) : False := by
  rw [(loop_none t row body hb L r i hn).1] at heq
  cases heq

theorem loop_some_eq (t : Core.Time) (row : Row)
    (body : PullRequest → Option Round × Round × Nat → Id (ForInStep (Option Round × Round × Nat)))
    (hb : BodySteps t row body) (L : List PullRequest) (r : Round) (i : Nat) (x : Judged)
    (hf : (linkedRounds t row L i).find? (fun x => decide (x.1 = .roundRejected)) = some x) {o : Round}
    (heq : (forIn L (none, r, i) body : Id _).1 = some o) : judged o = x := by
  obtain ⟨o', h1, h2⟩ := loop_some t row body hb L r i x hf
  rw [h1] at heq
  cases heq
  exact h2

theorem loop_some_fst (t : Core.Time) (row : Row)
    (body : PullRequest → Option Round × Round × Nat → Id (ForInStep (Option Round × Round × Nat)))
    (hb : BodySteps t row body) (L : List PullRequest) (r : Round) (i : Nat) (x : Judged)
    (hf : (linkedRounds t row L i).find? (fun x => decide (x.1 = .roundRejected)) = some x)
    (heq : (forIn L (none, r, i) body : Id _).1 = none) : False := by
  obtain ⟨o', h1, -⟩ := loop_some t row body hb L r i x hf
  rw [h1] at heq
  cases heq

theorem bind_id {α β : Type} (x : Id α) (f : α → Id β) : (x >>= f) = f x := rfl

/-- Closes `BodySteps` for the copy's loop body, branch by branch. -/
local macro "body_steps" : tactic =>
  `(tactic| ((intro _ _ _; dsimp only; repeat' split) <;> first | rfl | (exfalso; simp_all)))

/-- The copy's round of a task reads as `roundRule`, the round doc.go lines 708-725 state. -/
theorem reviewRound_rule (s : State) (T : Task) (row : Row) (t : Core.Time) :
    judged (reviewRound s T row t) = roundRule s T row t := by
  unfold reviewRound roundRule pullRounds
  simp only [Id.run, pure, bind_id, bne_iff_ne, ne_eq]
  by_cases hs : RoundStands T
  rotate_left
  · have hb : (!roundStands T) = true := by
      simpa using (show roundStands T ≠ true from fun h => hs ((roundStands_iff T).mp h))
    simp only [hb, hs, not_false_eq_true, ite_true]
    rfl
  have hb : (!roundStands T) = false := by simpa [roundStands_iff] using hs
  simp only [hb, hs, not_true_eq_false, ite_false, Bool.false_eq_true]
  obtain ⟨O, hO⟩ : ∃ O : Option PullRequest,
      (if ¬ s.pullRequest.state = "" then some s.pullRequest else none) = O := ⟨_, rfl⟩
  by_cases hp : s.pullRequest.state = "" <;>
    simp only [hp, not_true_eq_false, not_false_eq_true, ite_true, ite_false] at hO ⊢ <;>
    rw [hO]
  all_goals
    have hJ := judged_pull t row row.decision O true
    have hO1 : (pullRound t row row.decision O true).outcome = (pullRule t row row.decision O true).1 :=
      congrArg Prod.fst (pullRound_rule t row row.decision O true)
    have hset := pullRule_settled t row row.decision O true
    revert hJ hO1 hset
    generalize pullRule t row row.decision O true = P
    intro hJ hO1 hset
    have hA : (P.1, P.2, 0).1 = RoundOutcome.roundApproved →
        ((P.1, P.2, 0) : Judged) = (.roundApproved, .stuckNone, 0) := by
      intro ha
      simp only at ha
      rw [hset (by rw [ha]; decide), ha]
    by_cases hr : P.1 = .roundRejected
    · have hc : ((pullRound t row row.decision O true).outcome == .roundRejected || !worksLinks T) = true := by
        rw [hO1, hr]; rfl
      rw [ite_t hc, hJ, pick_rejected (P.1, P.2, 0) _ hr]
    have hc1 : ((pullRound t row row.decision O true).outcome == .roundRejected) = false := by
      rw [hO1]; simpa using hr
    by_cases hw : WorksLinks T
    · have hc : ¬ (((pullRound t row row.decision O true).outcome == .roundRejected || !worksLinks T) = true) := by
        rw [hc1, (worksLinks_iff T).mpr hw]; decide
      rw [ite_f hc, ite_t hw]
      rcases hf : (linkedRounds t row s.linked 0).find? (fun x => decide (x.1 = .roundRejected)) with _ | x
      · have hn : ∀ x ∈ linkedRounds t row s.linked 0, x.1 ≠ .roundRejected := by
          intro x hx h
          have := List.find?_eq_none.mp hf x hx
          simp [h] at this
        split
        · rename_i o heq
          refine (loop_none_fst t row _ ?_ s.linked _ 0 hn heq).elim
          body_steps
        · rw [(loop_none t row _ ?_ s.linked _ 0 hn).2, hJ, keep_fold _ (P.1, P.2, 0) hr hn,
            pick_firstOf (P.1, P.2, 0) _ hr hf hA]
          body_steps
      · split
        · rename_i o heq
          rw [loop_some_eq t row _ ?_ s.linked _ 0 x hf heq, pick_linked (P.1, P.2, 0) x _ hr hf]
          body_steps
        · rename_i heq
          refine (loop_some_fst t row _ ?_ s.linked _ 0 x hf heq).elim
          body_steps
    · have hwf : worksLinks T = false := Bool.eq_false_iff.mpr fun h => hw ((worksLinks_iff T).mp h)
      have hc : ((pullRound t row row.decision O true).outcome == .roundRejected || !worksLinks T) = true := by
        rw [hc1, hwf]; rfl
      rw [ite_t hc, ite_f hw, hJ, pick_firstOf (P.1, P.2, 0) _ hr rfl hA, firstOf_nil]

theorem roundRule_outcome (s : State) (T : Task) (row : Row) (t : Core.Time) :
    (roundRule s T row t).1 = (reviewRound s T row t).outcome := by
  rw [← reviewRound_rule]; rfl

theorem roundRule_cause (s : State) (T : Task) (row : Row) (t : Core.Time) :
    (roundRule s T row t).2.1 = (reviewRound s T row t).cause := by
  rw [← reviewRound_rule]; rfl

theorem roundRule_other (s : State) (T : Task) (row : Row) (t : Core.Time) :
    (roundRule s T row t).2.2 = (reviewRound s T row t).other := by
  rw [← reviewRound_rule]; rfl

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

/-! ## A linked draft neither blocks nor decides the round (LEGION, 2026-12-17 23:05Z)

The engine leaves a linked draft out of the review round (`mergesInRound`, `workflow/review.go`), and LEGION ruled at
2026-12-17 23:05Z (INFRA-3570) that the core keeps the engine's rule. Before it the copy judged every open linked pull
request, a draft among them, so a linked draft no review decided held a round the own pull request approved stuck
undecided at the reviewer's completion (`Witnesses/DraftLinked.lean`, `Faults/DraftJudged.lean`). The guarantee: the
round decides only on the pull requests that merge in it, so a linked draft neither blocks nor decides it
(`drafts_decide_nothing`, `drafts_alone_judge_nothing`), and the round names only a pull request that merges in it
(`round_names_a_member`), so the reviewer's completion, which settles the round the copy's `reviewRound` gives
(`settleRound`), is never told it is stuck undecided because of a pull request outside the round. -/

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

theorem body_yield (t : Core.Time) (row : Row)
    (body : PullRequest → Option Round × Round × Nat → Id (ForInStep (Option Round × Round × Nat)))
    (hb : BodySteps t row body) {pr : PullRequest} {r : Round} {i : Nat} {x : Option Round × Round × Nat}
    (h : body pr (none, r, i) = .yield x) : ∃ r' i', x = (none, r', i') := by
  rw [hb] at h
  split at h
  · cases h; exact ⟨_, _, rfl⟩
  · split at h
    · cases h
    · split at h <;> (cases h; exact ⟨_, _, rfl⟩)

theorem body_draft (t : Core.Time) (row : Row)
    (body : PullRequest → Option Round × Round × Nat → Id (ForInStep (Option Round × Round × Nat)))
    (hb : BodySteps t row body) {pr : PullRequest} (hd : pr.draft = true) (r : Round) (i : Nat) :
    body pr (none, r, i) = .yield (none, r, i + 1) := by
  rw [hb, ite_t ((leftOut_iff pr).mpr fun h => by simp [h.2] at hd)]

theorem loop_drafts (t : Core.Time) (row : Row)
    (body : PullRequest → Option Round × Round × Nat → Id (ForInStep (Option Round × Round × Nat)))
    (hb : BodySteps t row body) :
    ∀ (L L' : List PullRequest), DraftsOnly L L' → ∀ (r : Round) (i : Nat),
      (forIn L' (none, r, i) body : Id _) = forIn L (none, r, i) body
  | [], [], _, _, _ => rfl
  | [], _ :: _, h, _, _ => by simp [DraftsOnly] at h
  | _ :: _, [], h, _, _ => by simp [DraftsOnly] at h
  | a :: L, b :: L', h, r, i => by
    obtain ⟨hab, hrest⟩ : (a = b ∨ a.draft = true ∧ b.draft = true) ∧ DraftsOnly L L' := h
    have hsame : body b (none, r, i) = body a (none, r, i) := by
      rcases hab with rfl | ⟨ha, hb'⟩
      · rfl
      · rw [body_draft t row body hb ha, body_draft t row body hb hb']
    rw [List.forIn_cons, List.forIn_cons, hsame]
    cases hx : body a (none, r, i) with
    | done x => rfl
    | yield x =>
      obtain ⟨r', i', rfl⟩ := body_yield t row body hb hx
      exact loop_drafts t row body hb L L' hrest r' i'

theorem loop_skips (t : Core.Time) (row : Row)
    (body : PullRequest → Option Round × Round × Nat → Id (ForInStep (Option Round × Round × Nat)))
    (hb : BodySteps t row body) :
    ∀ (L : List PullRequest), (∀ pr ∈ L, pr.draft = true) → ∀ (r : Round) (i : Nat),
      (forIn L (none, r, i) body : Id _) = (none, r, i + L.length)
  | [], _, _, _ => rfl
  | pr :: L, h, r, i => by
    rw [List.forIn_cons, body_draft t row body hb (h pr List.mem_cons_self)]
    show (forIn L (none, r, i + 1) body : Id _) = _
    rw [loop_skips t row body hb L (fun p hp => h p (List.mem_cons_of_mem _ hp)) r (i + 1)]
    rw [List.length_cons, Nat.add_assoc, Nat.add_comm 1 L.length]

/-- A linked draft neither blocks nor decides the round: the copy's round is the same, every field of it, whatever
the linked drafts hold, their state and decision among it. -/
theorem drafts_decide_nothing : DraftsDecideNothing reviewRound := by
  intro s T row t L' h
  unfold reviewRound
  simp only [Id.run, pure, bind_id, bne_iff_ne, ne_eq]
  by_cases hp : s.pullRequest.state = "" <;>
    simp only [hp, not_true_eq_false, not_false_eq_true, ite_true, ite_false]
  all_goals
    rw [loop_drafts t row _ ?_ s.linked L' h]
    body_steps

/-- The run of LEGION's ruling and its control: where every linked pull request is a draft, the copy's round is the
round with no linked pull request. -/
theorem drafts_alone_judge_nothing : DraftsAloneJudgeNothing reviewRound := by
  intro s T row t h
  unfold reviewRound
  simp only [Id.run, pure, bind_id, bne_iff_ne, ne_eq]
  by_cases hp : s.pullRequest.state = "" <;>
    simp only [hp, not_true_eq_false, not_false_eq_true, ite_true, ite_false]
  all_goals
    rw [loop_skips t row _ ?_ s.linked h]
    all_goals first | rfl | body_steps

theorem pick_mem (xs : List Judged) : pick xs ∈ xs ∨ pick xs = (.roundApproved, .stuckNone, 0) := by
  unfold pick
  split
  next x hx => exact Or.inl (List.mem_of_find?_eq_some hx)
  next =>
    split
    next x hx => exact Or.inl (List.mem_of_find?_eq_some hx)
    next =>
      split
      next x hx => exact Or.inl (List.mem_of_find?_eq_some hx)
      next => exact Or.inr rfl

theorem linkedRounds_mem (t : Core.Time) (row : Row) :
    ∀ (L : List PullRequest) (i : Nat) (x : Judged), x ∈ linkedRounds t row L i →
      ∃ k, x.2.2 = i + k + 1 ∧ InRound (L.getD k default)
  | [], _, _, h => by simp [linkedRounds] at h
  | pr :: L, i, x, h => by
    by_cases ho : InRound pr
    · simp only [linkedRounds, ho, ite_true, List.mem_cons] at h
      rcases h with rfl | h
      · exact ⟨0, rfl, by simpa using ho⟩
      · obtain ⟨k, hk, hin⟩ := linkedRounds_mem t row L (i + 1) x h
        exact ⟨k + 1, by rw [hk]; omega, by simpa using hin⟩
    · simp only [linkedRounds, ho, ite_false] at h
      obtain ⟨k, hk, hin⟩ := linkedRounds_mem t row L (i + 1) x h
      exact ⟨k + 1, by rw [hk]; omega, by simpa using hin⟩

/-- The round names only a pull request that merges in it: where it is of a linked pull request (`other`, counted
from 1), that one is open and no draft. So a round stuck undecided is never of a linked pull request outside the
round, and the review-stuck notice the reviewer's completion tells (`settleRound`, `why` the round's reason) is
never of one. -/
theorem round_names_a_member (s : State) (T : Task) (row : Row) (t : Core.Time) (n : Nat)
    (h : (reviewRound s T row t).other = n + 1) : InRound (s.linked.getD n default) := by
  rw [← roundRule_other] at h
  unfold roundRule at h
  split at h
  · simp at h
  · have hm := pick_mem (pullRounds s T row t)
    generalize pick (pullRounds s T row t) = p at h hm
    rcases hm with hm | rfl
    · simp only [pullRounds, List.mem_cons] at hm
      rcases hm with rfl | hm
      · simp at h
      · split at hm
        · obtain ⟨k, hk, hin⟩ := linkedRounds_mem t row s.linked 0 p hm
          have : k = n := by omega
          subst this
          exact hin
        · simp at hm
    · simp at h

/-- info: 'Workflow.RoundRules.mergeOutcomeOf_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mergeOutcomeOf_eq
/-- info: 'Workflow.RoundRules.pullRound_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullRound_rule
/-- info: 'Workflow.RoundRules.reviewRound_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reviewRound_rule
/-- info: 'Workflow.RoundRules.drafts_decide_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms drafts_decide_nothing
/--
info: 'Workflow.RoundRules.drafts_alone_judge_nothing' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms drafts_alone_judge_nothing
/-- info: 'Workflow.RoundRules.round_names_a_member' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms round_names_a_member

end Workflow.RoundRules
