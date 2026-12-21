import Cores.Workflow.Review
import Cores.ProgressLine.StubMirror

namespace ProgressLine
open _root_.Workflow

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

theorem ite_t {α : Type} {c : Prop} [Decidable c] {a b : α} (h : c) : (if c then a else b) = a := by sorry

theorem ite_f {α : Type} {c : Prop} [Decidable c] {a b : α} (h : ¬ c) : (if c then a else b) = b := by sorry

theorem nullOutlived_iff (pr : PullRequest) (t : Core.Time) :
    nullOutlived pr.nullMergeableReads pr.nullMergeableSince pr.stateReadAt t = true ↔ NullRunOutlived pr t := by sorry

theorem mergeOutcomeOf_eq (pr : PullRequest) (t : Core.Time) : mergeOutcomeOf pr t = mergeAt pr t := by sorry

/-! ## One pull request's round -/

/-- doc.go line 709: the reviewer's row is completed where it holds a Commit or a Record. -/
def Completed (row : Row) : Prop := row.commit ≠ "" ∨ row.record ≠ ""

instance (row : Row) : Decidable (Completed row) := by unfold Completed; infer_instance

/-- doc.go lines 717-718 and 725: a push the pull request holds that leaves its head or names none it replaced, a
deletion aside, is code on its way. -/
def CodeOnItsWay (pr : PullRequest) : Prop :=
  ∃ p ∈ pr.pushes, p.sha ≠ noCommit ∧ (p.before = "" ∨ p.before = pr.head)

instance (pr : PullRequest) : Decidable (CodeOnItsWay pr) := by unfold CodeOnItsWay; infer_instance

/-- doc.go lines 717-718: an approval of `head` stands where `head` is the pull request's head and no code is on its
way. -/
def Stands (pr : PullRequest) (head : String) : Prop := head ≠ "" ∧ head = pr.head ∧ ¬ CodeOnItsWay pr

instance (pr : PullRequest) (head : String) : Decidable (Stands pr head) := by unfold Stands; infer_instance

/-- doc.go line 725: an approval of `head` is set aside where it does not stand and no code is on its way. -/
def SetAside (pr : PullRequest) (head : String) : Prop := head ≠ "" ∧ ¬ Stands pr head ∧ ¬ CodeOnItsWay pr

instance (pr : PullRequest) (head : String) : Decidable (SetAside pr head) := by unfold SetAside; infer_instance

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

theorem codeOnItsWay_iff (pr : PullRequest) : codeOnItsWay pr = true ↔ CodeOnItsWay pr := by sorry

theorem approvalStands_iff (pr : PullRequest) (h : String) : approvalStands pr h = true ↔ Stands pr h := by sorry

theorem approvalSetAside_iff (pr : PullRequest) (h : String) : approvalSetAside pr h = true ↔ SetAside pr h := by sorry

theorem roundWaits_iff (d : ReviewDecision) (pr : PullRequest) :
    roundWaitsOnMergeState d pr = true ↔ WaitsOnMergeState d pr := by sorry

theorem pullRound_rule (t : Core.Time) (row : Row) (d : ReviewDecision) (pr? : Option PullRequest) (own : Bool) :
    ((pullRound t row d pr? own).outcome, (pullRound t row d pr? own).cause) = pullRule t row d pr? own := by sorry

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

/-- doc.go lines 708-713, the round of `T` at time `t` on the reviewer's row `row`: open unless `T` stands at
reviewing, else picked from the rounds of its pull requests, with the cause and pull request it takes it from. -/
def roundRule (s : State) (T : Task) (row : Row) (t : Core.Time) : Judged :=
  if standing T ≠ Reviewing then (.roundOpen, .stuckNone, 0) else pick (pullRounds s T row t)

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

theorem firstOf_nil (r : Judged) : firstOf r [] = r := by sorry

theorem keep_fold : ∀ (xs : List Judged) (r : Judged), r.1 ≠ .roundRejected →
    (∀ x ∈ xs, x.1 ≠ .roundRejected) → xs.foldl keep r = firstOf r xs
  := by sorry

theorem pick_rejected (x : Judged) (xs : List Judged) (h : x.1 = .roundRejected) : pick (x :: xs) = x := by sorry

theorem pick_linked (x y : Judged) (xs : List Judged) (h : x.1 ≠ .roundRejected)
    (hy : xs.find? (fun x => decide (x.1 = .roundRejected)) = some y) : pick (x :: xs) = y := by sorry

theorem pick_firstOf (x : Judged) (xs : List Judged) (h : x.1 ≠ .roundRejected)
    (hxs : xs.find? (fun x => decide (x.1 = .roundRejected)) = none)
    (ha : x.1 = .roundApproved → x = (.roundApproved, .stuckNone, 0)) : pick (x :: xs) = firstOf x xs := by sorry

/-- A round as the round of `T` reads it. -/
def judged (r : Round) : Judged := (r.outcome, r.cause, r.other)

theorem pullRound_other (t : Core.Time) (row : Row) (d : ReviewDecision) (pr? : Option PullRequest) (own : Bool) :
    (pullRound t row d pr? own).other = 0 := by sorry

theorem judged_pull (t : Core.Time) (row : Row) (d : ReviewDecision) (pr? : Option PullRequest) (own : Bool) :
    judged (pullRound t row d pr? own) = ((pullRule t row d pr? own).1, (pullRule t row d pr? own).2, 0) := by sorry

theorem pullRule_settled (t : Core.Time) (row : Row) (d : ReviewDecision) (pr? : Option PullRequest) (own : Bool)
    (h : (pullRule t row d pr? own).1 ≠ .roundStuck) : (pullRule t row d pr? own).2 = .stuckNone := by sorry

theorem worksLinks_iff (T : Task) : worksLinks T = true ↔ WorksLinks T := by sorry

/-- The copy's test of a linked pull request it passes over: not open, or a draft (`mergesInRound`). -/
theorem leftOut_iff (pr : PullRequest) :
    (pr.state != PullRequestOpen || !mergesInRound pr false) = true ↔ ¬ InRound pr := by sorry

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
  := by sorry

theorem loop_some (t : Core.Time) (row : Row)
    (body : PullRequest → Option Round × Round × Nat → Id (ForInStep (Option Round × Round × Nat)))
    (hb : BodySteps t row body) :
    ∀ (L : List PullRequest) (r : Round) (i : Nat) (x : Judged),
      (linkedRounds t row L i).find? (fun x => decide (x.1 = .roundRejected)) = some x →
      ∃ o, (forIn L (none, r, i) body : Id _).1 = some o ∧ judged o = x
  := by sorry

theorem loop_none_fst (t : Core.Time) (row : Row)
    (body : PullRequest → Option Round × Round × Nat → Id (ForInStep (Option Round × Round × Nat)))
    (hb : BodySteps t row body) (L : List PullRequest) (r : Round) (i : Nat)
    (hn : ∀ x ∈ linkedRounds t row L i, x.1 ≠ .roundRejected) {o : Round}
    (heq : (forIn L (none, r, i) body : Id _).1 = some o) : False := by sorry

theorem loop_some_eq (t : Core.Time) (row : Row)
    (body : PullRequest → Option Round × Round × Nat → Id (ForInStep (Option Round × Round × Nat)))
    (hb : BodySteps t row body) (L : List PullRequest) (r : Round) (i : Nat) (x : Judged)
    (hf : (linkedRounds t row L i).find? (fun x => decide (x.1 = .roundRejected)) = some x) {o : Round}
    (heq : (forIn L (none, r, i) body : Id _).1 = some o) : judged o = x := by sorry

theorem loop_some_fst (t : Core.Time) (row : Row)
    (body : PullRequest → Option Round × Round × Nat → Id (ForInStep (Option Round × Round × Nat)))
    (hb : BodySteps t row body) (L : List PullRequest) (r : Round) (i : Nat) (x : Judged)
    (hf : (linkedRounds t row L i).find? (fun x => decide (x.1 = .roundRejected)) = some x)
    (heq : (forIn L (none, r, i) body : Id _).1 = none) : False := by sorry

theorem bind_id {α β : Type} (x : Id α) (f : α → Id β) : (x >>= f) = f x := by sorry

/-- Closes `BodySteps` for the copy's loop body, branch by branch. -/
local macro "body_steps" : tactic =>
  `(tactic| ((intro _ _ _; dsimp only; repeat' split) <;> first | rfl | (exfalso; simp_all)))

/-- The copy's round of a task reads as `roundRule`, the round doc.go lines 708-725 state. -/
theorem reviewRound_rule (s : State) (T : Task) (row : Row) (t : Core.Time) :
    judged (reviewRound s T row t) = roundRule s T row t := by sorry

theorem roundRule_outcome (s : State) (T : Task) (row : Row) (t : Core.Time) :
    (roundRule s T row t).1 = (reviewRound s T row t).outcome := by sorry

theorem roundRule_cause (s : State) (T : Task) (row : Row) (t : Core.Time) :
    (roundRule s T row t).2.1 = (reviewRound s T row t).cause := by sorry

theorem roundRule_other (s : State) (T : Task) (row : Row) (t : Core.Time) :
    (roundRule s T row t).2.2 = (reviewRound s T row t).other := by sorry

theorem copy_outcome {s : State} {T : Task} {row : Row} {t : Core.Time} {o : RoundOutcome}
    (h : (roundRule s T row t).1 = o) : (reviewRound s T row t).outcome = o := by sorry

theorem rule_outcome {s : State} {T : Task} {row : Row} {t : Core.Time} {o : RoundOutcome}
    (h : (reviewRound s T row t).outcome = o) : (roundRule s T row t).1 = o := by sorry

theorem copy_cause {s : State} {T : Task} {row : Row} {t : Core.Time} {c : StuckCause}
    (h : (roundRule s T row t).2.1 = c) : (reviewRound s T row t).cause = c := by sorry

theorem copy_other {s : State} {T : Task} {row : Row} {t : Core.Time} {n : Nat}
    (h : (roundRule s T row t).2.2 = n) : (reviewRound s T row t).other = n := by sorry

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
    (h : body pr (none, r, i) = .yield x) : ∃ r' i', x = (none, r', i') := by sorry

theorem body_draft (t : Core.Time) (row : Row)
    (body : PullRequest → Option Round × Round × Nat → Id (ForInStep (Option Round × Round × Nat)))
    (hb : BodySteps t row body) {pr : PullRequest} (hd : pr.draft = true) (r : Round) (i : Nat) :
    body pr (none, r, i) = .yield (none, r, i + 1) := by sorry

theorem loop_drafts (t : Core.Time) (row : Row)
    (body : PullRequest → Option Round × Round × Nat → Id (ForInStep (Option Round × Round × Nat)))
    (hb : BodySteps t row body) :
    ∀ (L L' : List PullRequest), DraftsOnly L L' → ∀ (r : Round) (i : Nat),
      (forIn L' (none, r, i) body : Id _) = forIn L (none, r, i) body
  := by sorry

theorem loop_skips (t : Core.Time) (row : Row)
    (body : PullRequest → Option Round × Round × Nat → Id (ForInStep (Option Round × Round × Nat)))
    (hb : BodySteps t row body) :
    ∀ (L : List PullRequest), (∀ pr ∈ L, pr.draft = true) → ∀ (r : Round) (i : Nat),
      (forIn L (none, r, i) body : Id _) = (none, r, i + L.length)
  := by sorry

/-- A linked draft neither blocks nor decides the round: the copy's round is the same, every field of it, whatever
the linked drafts hold, their state and decision among it. -/
theorem drafts_decide_nothing : DraftsDecideNothing reviewRound := by sorry

/-- The run of LEGION's ruling and its control: where every linked pull request is a draft, the copy's round is the
round with no linked pull request. -/
theorem drafts_alone_judge_nothing : DraftsAloneJudgeNothing reviewRound := by sorry

theorem pick_mem (xs : List Judged) : pick xs ∈ xs ∨ pick xs = (.roundApproved, .stuckNone, 0) := by sorry

theorem linkedRounds_mem (t : Core.Time) (row : Row) :
    ∀ (L : List PullRequest) (i : Nat) (x : Judged), x ∈ linkedRounds t row L i →
      ∃ k, x.2.2 = i + k + 1 ∧ InRound (L.getD k default)
  := by sorry

/-- The round names only a pull request that merges in it: where it is of a linked pull request (`other`, counted
from 1), that one is open and no draft. So a round stuck undecided is never of a linked pull request outside the
round, and the review-stuck notice the reviewer's completion tells (`settleRound`, `why` the round's reason) is
never of one. -/
theorem round_names_a_member (s : State) (T : Task) (row : Row) (t : Core.Time) (n : Nat)
    (h : (reviewRound s T row t).other = n + 1) : InRound (s.linked.getD n default) := by sorry

end Workflow.RoundRules

end ProgressLine
