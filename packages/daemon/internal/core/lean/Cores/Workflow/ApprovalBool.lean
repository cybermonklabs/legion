import Cores.Workflow.ApprovalKept
import Cores.Workflow.PullRequestRules

/-!
# The approval is yes or no: what one step of the copy does to it

INFRA-3570 spec v117, R13, with the owner's answer to D7 (INFRA-3570 ask cb294037, 2026-12-19 00:48:34Z; LEGION
00:52:59Z), as S3's Go c2101c3a reads it: the approval of a task's own pull request is yes or no, with the head the
review approved (`Approval`, `core/workflow/review.go:38-43` at c2101c3a). Only a review that decides and approves the
head of the task's own pull request sets yes, and, since c2101c3a, a forward move of the head at the merge carries a
pre-upgrade approval the reviewer's row recorded for the head it starts from (`carryLegacyApproval`,
`core/workflow/approval.go:531-550`); the reset events of `resetBy` (a head change without a forward merge of main, a
dismissal, a request for changes) clear it when they happen; a change of base resets nothing, and a merge of main never
resets. The merger is told merge only where no stale step runs again and, on a line with a reviewer's step, the
approval reads yes (`tellMerger`, `approval.go:150` and `:156`).

Three guarantees, each over the copy's whole `step`, at every state and every event:

1. `step_merges_only_on_yes`: a step that newly tells the merger to merge a head leaves the approval reading yes, or a
   task of the input stands on a line with no reviewer's step.
2. `step_reset_reads_no`: a reset event (`ResetEvent`: a change of the task's own pull request that `resetBy` names, no
   expiry of a deferred read; a dismissal of a review of it, a request for changes that decides, R27, where its round
   stands or is held) leaves the approval reading no; and `step_yes_only_by_approving_review`: an approval that reads
   no reads yes after a step only where the step's event is a review that approves the head of the task's pull
   request, or the legacy carry (`LegacyCarry`).
3. `step_merge_of_main_keeps` and `step_base_change_keeps`: a change with no new work (a merge of main, extra edits
   included) leaves the approval as it was, or carries the legacy approval; a change that leaves the head where it was
   (a change of base) leaves it as it was.

Each statement c2101c3a made false is restated, its old form refuted on the copy (`approval_yes_not_ext` here; the
others in `Faults/ApprovalBool.lean`, beside the plants their new forms refuse).

The proofs walk the step with `ApprovalKept`'s frame `Ak`: every function but the approval's writers keeps the
approval; where it reads no, the merger is told only to hold, or to merge a line with no reviewer's step; and every
task stays on a line of the input. The writers are read here: `gatePull` (the gate's own event), `changeOn` with
`resetOn` and `carryLegacyApproval`, and `reviewOn` with `resetOn` and `startApproval`.

`Faults/ApprovalBool.lean` plants the faults, each refuted with a control; `Witnesses/ApprovalBool.lean` holds the table
of `resetBy`.
-/

namespace Workflow.ApprovalBool

open Workflow

set_option linter.unusedSimpArgs false

/-! ## The definitions' facts -/

/-- Two approvals that read alike and name one approved head are equal. Restated for S3's Go c2101c3a (old form:
`a.yes = b.yes → a = b`): `Approval` gained the head the review approved (`core/workflow/review.go:38-43`), so `yes`
alone no longer determines it (`approval_yes_not_ext`). -/
theorem approval_ext {a b : Approval} (h : a.yes = b.yes) (hh : a.head = b.head) : a = b := by
  cases a; cases b; cases h; cases hh; rfl

/-- The witness that `approval_ext`'s old form is false since c2101c3a: two approvals that read yes at two heads. -/
theorem approval_yes_not_ext : ¬ ∀ a b : Approval, a.yes = b.yes → a = b := fun h =>
  absurd (h { yes := true, head := "h2" } { yes := true, head := "" } rfl) (by decide)

/-- `resetBy` of a change. Restated for S3's Go c2101c3a (old form: new work at a new head, with the old words): a
return to the exact head an approval that reads yes approved resets nothing (`core/workflow/approval.go:244-247`). -/
theorem resetBy_change (o n : PullRequest) (w : Bool) :
    resetBy (.change o n w) =
      if (w && n.head != o.head && !(o.approval.yes && o.approval.head != "" && n.head == o.approval.head)) = true then
        some ("the head changed without a forward merge of main", true)
      else none := rfl

/-- A change resets only where the event carries new work at a new head that is not the approved head. -/
theorem resetBy_change_isSome (o n : PullRequest) (w : Bool) :
    (resetBy (.change o n w)).isSome =
      (w && n.head != o.head && !(o.approval.yes && o.approval.head != "" && n.head == o.approval.head)) := by
  rw [resetBy_change]
  cases (w && n.head != o.head && !(o.approval.yes && o.approval.head != "" && n.head == o.approval.head)) <;> rfl

theorem resetBy_review_isSome (rv : Review) :
    (resetBy (.review rv)).isSome = (rv.state == "dismissed" || rv.state == DecisionChangesRequested) := by
  unfold resetBy
  by_cases h1 : rv.state = "dismissed"
  · simp [h1]
  · by_cases h2 : rv.state = DecisionChangesRequested
    · simp [h1, h2, DecisionChangesRequested]
    · have h2' : ¬ rv.state = "changes_requested" := h2
      simp [h1, h2', DecisionChangesRequested]

/-- The approval the gate's own event leaves on the task's own pull request: the state's, cleared (`Approval{}`) where
it read yes and the change is a reset event (`resetBy`). Restated for S3's Go c2101c3a (old form: `{ yes := false }`
where it read yes, the event carried new work and the head moved): a reset clears the approved head with the approval
(Go `gatePull`, `core/workflow/held.go:11-18`), and a return to the exact approved head resets nothing. -/
def changed (old : PullRequest) (p : PullRequestEvent) : Approval :=
  if ((resetBy (.change old p.pullRequest p.newWork)).isSome && old.approval.yes) = true then
    { yes := false, head := "" }
  else old.approval

/-- The task's own pull request as an event of it takes the state's place, before any reset (`gatePull`, `changeOn`):
the event's, with the fields the core alone writes kept from `old`. -/
def taken (old : PullRequest) (p : PullRequestEvent) : PullRequest :=
  { p.pullRequest with approval := old.approval, resetWhy := old.resetWhy, mergerTold := old.mergerTold,
                       seenAt := old.seenAt, seenId := old.seenId }

theorem gatePull_approval (old : PullRequest) (p : PullRequestEvent) :
    (gatePull old p).approval = changed old p := by
  unfold gatePull changed
  simp only [resetBy_change]
  by_cases hc : (p.newWork && p.pullRequest.head != old.head &&
      !(old.approval.yes && old.approval.head != "" && p.pullRequest.head == old.approval.head)) = true
  · simp only [hc, ↓reduceIte, Option.isSome_some, Bool.true_and]
    cases old.approval.yes <;> rfl
  · simp only [hc, Bool.false_eq_true, ↓reduceIte, Option.isSome_none, Bool.false_and]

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
  rw [resetBy_change_isSome]
  rcases h with h | h <;> simp [h]

/-- A reset event leaves no. -/
theorem changed_no {old : PullRequest} {p : PullRequestEvent}
    (h : (resetBy (.change old p.pullRequest p.newWork)).isSome = true) : (changed old p).yes = false := by
  unfold changed
  rw [h, Bool.true_and]
  split
  · rfl
  · rename_i hy
    simpa using hy

/-! ## The legacy carry -/

/-- Go `carryLegacyApproval`'s test (`core/workflow/approval.go:531-541` at c2101c3a) at the move of the task's own pull
request to `p.pullRequest` from `s`'s: the task at `ti` stands at its merge on a line with a reviewer's step, the pull
request the event carries is open, no approval reads yes, none was ever reset (`resetWhy` empty), no rerun is owed, and
the reviewer's row recorded an approval of exactly the head the move starts from. -/
def carries (s : State) (ti : Nat) (p : PullRequestEvent) : Bool :=
  let t := s.tasks.getD ti default
  let place := rolePlace t Reviewer
  let d := (rowAt s.rows t.id place Reviewer).decision
  !(place == 0 || standing t != Merging || p.pullRequest.state != PullRequestOpen || s.pullRequest.approval.yes ||
      s.pullRequest.resetWhy != "" || !t.reruns.isEmpty) &&
    (s.pullRequest.head != "" && d.state == DecisionApproved && d.head == s.pullRequest.head)

/-- The approval a change of the task's own pull request leaves (Go `changeOn`, `core/workflow/approval.go:502-529` at
c2101c3a): `changed` where the change carries new work; a move of the head with no new work carries the legacy
approval, yes at the head the move starts from, where `carries` holds (`carryLegacyApproval`, `approval.go:512-514`);
else the approval as it was. -/
def changedOn (s : State) (ti : Nat) (p : PullRequestEvent) : Approval :=
  if p.newWork = true then changed s.pullRequest p
  else if (s.pullRequest.head != p.pullRequest.head && carries s ti p) = true then
    { yes := true, head := s.pullRequest.head }
  else s.pullRequest.approval

/-- The approval a change of a pull request (any cause but a review) leaves on the task's own: the gate's own event's
(`changed`), else `changeOn`'s at the task the event names (`changedOn`). -/
def changedBy (s : State) (p : PullRequestEvent) : Approval :=
  if p.cause = "" then changed s.pullRequest p else changedOn s (taskIndex s.tasks p.task).1 p

theorem changedOn_new {s : State} {ti : Nat} {p : PullRequestEvent} (hw : p.newWork = true) :
    changedOn s ti p = changed s.pullRequest p := by
  unfold changedOn
  rw [if_pos hw]

theorem changedOn_keeps {s : State} {ti : Nat} {p : PullRequestEvent} (hw : p.newWork = false) :
    changedOn s ti p = s.pullRequest.approval ∨
      (p.pullRequest.head ≠ s.pullRequest.head ∧ carries s ti p = true) ∧
        changedOn s ti p = { yes := true, head := s.pullRequest.head } := by
  have hw' : ¬ p.newWork = true := by simp [hw]
  unfold changedOn
  rw [if_neg hw']
  split
  · rename_i hc
    simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hc
    exact Or.inr ⟨⟨fun h => hc.1 h.symm, hc.2⟩, rfl⟩
  · exact Or.inl rfl

theorem changedOn_same {s : State} {ti : Nat} {p : PullRequestEvent} (hh : p.pullRequest.head = s.pullRequest.head) :
    changedOn s ti p = s.pullRequest.approval := by
  unfold changedOn
  split
  · exact changed_keeps (Or.inr hh)
  · have hb : (s.pullRequest.head != p.pullRequest.head) = false := by simp [hh]
    rw [hb, Bool.false_and]
    rfl

theorem changedOn_no {s : State} {ti : Nat} {p : PullRequestEvent}
    (h : (resetBy (.change s.pullRequest p.pullRequest p.newWork)).isSome = true) : (changedOn s ti p).yes = false := by
  have hw : p.newWork = true := by
    have h' := h
    rw [resetBy_change_isSome] at h'
    simp only [Bool.and_eq_true] at h'
    exact h'.1.1
  rw [changedOn_new hw]
  exact changed_no h

theorem changedOn_yes {s : State} {ti : Nat} {p : PullRequestEvent} (h : (changedOn s ti p).yes = true) :
    s.pullRequest.approval.yes = true ∨
      p.newWork = false ∧ p.pullRequest.head ≠ s.pullRequest.head ∧ carries s ti p = true := by
  cases hw : p.newWork
  · rcases changedOn_keeps (ti := ti) hw with he | ⟨⟨hh, hc⟩, -⟩
    · rw [he] at h
      exact Or.inl h
    · exact Or.inr ⟨rfl, hh, hc⟩
  · rw [changedOn_new hw] at h
    exact Or.inl (changed_yes h)

/-- Off the merge `carries` fails, so `changeOn`'s approval is the gate's. -/
theorem changedOn_off_merge {s : State} {ti : Nat} {p : PullRequestEvent}
    (hs : standing (s.tasks.getD ti default) ≠ Merging) : changedOn s ti p = changed s.pullRequest p := by
  have hc : carries s ti p = false := by
    have hm : (standing (s.tasks.getD ti default) != Merging) = true := by simpa using hs
    unfold carries
    simp [hm]
  unfold changedOn
  split
  · rfl
  · rename_i hw
    rw [hc, Bool.and_false]
    simp only [Bool.false_eq_true, ↓reduceIte]
    exact (changed_keeps (Or.inl (by simpa using hw))).symm

theorem changedBy_no {s : State} {p : PullRequestEvent}
    (h : (resetBy (.change s.pullRequest p.pullRequest p.newWork)).isSome = true) : (changedBy s p).yes = false := by
  unfold changedBy
  split
  · exact changed_no h
  · exact changedOn_no h

theorem changedBy_yes {s : State} {p : PullRequestEvent} (h : (changedBy s p).yes = true) :
    s.pullRequest.approval.yes = true ∨ p.cause ≠ "" ∧ p.newWork = false ∧
      p.pullRequest.head ≠ s.pullRequest.head ∧ carries s (taskIndex s.tasks p.task).1 p = true := by
  unfold changedBy at h
  split at h
  · exact Or.inl (changed_yes h)
  · rename_i hc0
    rcases changedOn_yes h with h' | ⟨hw, hh, hc⟩
    · exact Or.inl h'
    · exact Or.inr ⟨hc0, hw, hh, hc⟩

theorem changedBy_work {s : State} {p : PullRequestEvent} (hw : p.newWork = false) :
    changedBy s p = s.pullRequest.approval ∨
      p.cause ≠ "" ∧ p.pullRequest.head ≠ s.pullRequest.head ∧ carries s (taskIndex s.tasks p.task).1 p = true ∧
        changedBy s p = { yes := true, head := s.pullRequest.head } := by
  unfold changedBy
  split
  · exact Or.inl (changed_keeps (Or.inl hw))
  · rename_i hc0
    rcases changedOn_keeps (ti := (taskIndex s.tasks p.task).1) hw with h | ⟨⟨hh, hc⟩, h⟩
    · exact Or.inl h
    · exact Or.inr ⟨hc0, hh, hc, h⟩

theorem changedBy_same {s : State} {p : PullRequestEvent} (hh : p.pullRequest.head = s.pullRequest.head) :
    changedBy s p = s.pullRequest.approval := by
  unfold changedBy
  split
  · exact changed_keeps (Or.inr hh)
  · exact changedOn_same hh

/-- `rolePlace` read at a place below the line's first reads the line alone (`CaseRules.rolePlace_rule`). -/
theorem stepOf_zero (u : Task) (hu : u.«at» = 0) : CaseRules.stepOf u u.«at» = none := by
  unfold CaseRules.stepOf
  rw [hu]
  exact if_neg fun hp => absurd hp.1 (by decide)

/-- A line with no reviewer's step at some place reads no reviewer's place at no place: `noReviewerStep` is decided by
the reviewer's place of a task on the line standing at place 0. -/
theorem noReviewerStep_zero {l : List LineStep} (h : noReviewerStep l) :
    rolePlace { (default : Task) with line := l } Reviewer = 0 := by
  obtain ⟨a, ha⟩ := h
  rw [CaseRules.rolePlace_rule] at ha ⊢
  unfold CaseRules.rolePlaceOf at ha ⊢
  rw [stepOf_zero { (default : Task) with line := l } rfl]
  split at ha
  · rename_i hs
    rw [stepOf_zero { (default : Task) with line := l, «at» := a } ha] at hs
    simp at hs
  · simpa [CaseRules.places] using ha

/-! ## The writers, in the frame -/

/-- A stepping whose approval is `a`, whose mark is `m0` and whose tasks stand on `L` keeps the frame `⟨a, m0, L⟩`. -/
theorem ak_exact {st : Stepping} {a : Approval} {m0 : String} {L : List (List LineStep)}
    (ha : st.s.pullRequest.approval = a) (hm : st.s.pullRequest.mergerTold = m0) (hl : LinesOk L st.s.tasks) :
    Ak ⟨a, m0, L⟩ st :=
  ⟨ha, fun _ => Or.inl (Or.inl hm), hl⟩

/-- Tasks equal to tasks on `L` stand on `L`. -/
theorem linesOk_eq {L : List (List LineStep)} {a b : List Task} (h : a = b) (hl : LinesOk L b) : LinesOk L a :=
  h ▸ hl

/-- `resetApproval` clears an approval that reads yes, else leaves it as it was; a stepping whose mark is `m0` or a hold
keeps the frame of what it leaves, whether or not the task stands at its merge (Go 095e77b9). Restated for S3's Go
c2101c3a (old form: `{ yes := false }` where it read yes): the reset clears the approved head too (`Approval{}`). -/
theorem resetApproval_frame (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool)
    {m0 : String} {L : List (List LineStep)} (hm : HoldOr m0 st.s.pullRequest.mergerTold)
    (hl : LinesOk L st.s.tasks) :
    Ak ⟨if st.s.pullRequest.approval.yes = true then { yes := false, head := "" } else st.s.pullRequest.approval, m0,
      L⟩ (resetApproval st ti why stale newCommit) := by
  unfold resetApproval
  by_cases hy : st.s.pullRequest.approval.yes = true
  · simp only [hy, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    have h0 : Ak ⟨{ yes := false, head := "" }, m0, L⟩
        { st with s.pullRequest.approval := { yes := false, head := "" }, s.pullRequest.resetWhy := why } :=
      ⟨rfl, fun _ => Or.inl hm, hl⟩
    split
    · exact Ak.rerunAgain h0
    · exact h0
  · have hn : st.s.pullRequest.approval.yes = false := by simpa using hy
    simp only [hn, Bool.not_false, ↓reduceIte, Bool.false_eq_true]
    exact ⟨rfl, fun _ => Or.inl hm, hl⟩

theorem resetApproval_no_frame (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool)
    {m0 : String} {L : List (List LineStep)} (hm : HoldOr m0 st.s.pullRequest.mergerTold)
    (hl : LinesOk L st.s.tasks) :
    ∃ A', Ak ⟨A', m0, L⟩ (resetApproval st ti why stale newCommit) ∧ A'.yes = false := by
  refine ⟨_, resetApproval_frame st ti why stale newCommit hm hl, ?_⟩
  by_cases hy : st.s.pullRequest.approval.yes = true
  · simp [hy]
  · simp [hy]

/-- `resetOn` of a reset event leaves no: it clears an approval that reads yes, and where it reads no a head change
without a forward merge of main at the merge keeps or writes why and runs the stale steps again (`rerunAgain`), keeping
it; of another event, the stepping as it was. -/
theorem resetOn_frame (st : Stepping) (ti : Nat) (x : OwnEvent) {m0 : String} {L : List (List LineStep)}
    (hm : HoldOr m0 st.s.pullRequest.mergerTold) (hl : LinesOk L st.s.tasks) :
    ∃ A', Ak ⟨A', m0, L⟩ (resetOn st ti x) ∧
      ((resetBy x).isSome = true → A'.yes = false) ∧ ((resetBy x).isSome = false → A' = st.s.pullRequest.approval) := by
  unfold resetOn
  split
  · rename_i why testing hx
    dsimp only
    split
    · obtain ⟨A', hA, hno⟩ := resetApproval_no_frame st ti why
        (stalePlaces st.s (st.s.tasks.getD ti default) testing) testing hm hl
      exact ⟨A', hA, fun _ => hno, fun h => (by rw [hx] at h; cases h)⟩
    · rename_i hy
      have hn : st.s.pullRequest.approval.yes = false := by simpa using hy
      refine ⟨st.s.pullRequest.approval, ?_, fun _ => hn, fun h => by simp [hx] at h⟩
      refine ak_ite (Ak.rerunAgain (ak_ite ?_ ?_)) ?_
      all_goals exact ⟨rfl, fun _ => Or.inl hm, hl⟩
  · rename_i hx
    exact ⟨_, ⟨rfl, fun _ => Or.inl hm, hl⟩, fun h => (by rw [hx] at h; cases h), fun _ => rfl⟩

/-- `startApproval` sets yes only where its decision approves the head; it clears the approval or keeps it otherwise. -/
theorem startApproval_frame (st : Stepping) (d : ReviewDecision) (rv : Review) {m0 : String}
    {L : List (List LineStep)} (hm : HoldOr m0 st.s.pullRequest.mergerTold) (hl : LinesOk L st.s.tasks) :
    ∃ A', Ak ⟨A', m0, L⟩ (startApproval st d rv) ∧
      (A'.yes = true → st.s.pullRequest.approval.yes = true ∨
        d.state = DecisionApproved ∧ d.head ≠ "" ∧ d.head = st.s.pullRequest.head) ∧
      (d.state ≠ DecisionApproved → (resetBy (.review rv)).isSome = true → A'.yes = false) := by
  unfold startApproval
  dsimp only
  by_cases hd : d.state = DecisionApproved
  · simp only [hd, beq_self_eq_true, ↓reduceIte]
    by_cases hh : (d.head == "" || d.head != st.s.pullRequest.head) = true
    · simp only [hh, ↓reduceIte]
      exact ⟨_, ⟨rfl, fun _ => Or.inl (Or.inl hm), hl⟩, fun h => Or.inl h, fun h => by simp_all⟩
    · simp only [hh, Bool.false_eq_true, ↓reduceIte]
      simp only [Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hh
      exact ⟨{ yes := true, head := d.head }, ⟨rfl, fun h => (by cases h), hl⟩,
        fun _ => Or.inr ⟨by simp [hd], hh.1, hh.2⟩, fun h => by simp_all⟩
  · have hd' : (d.state == DecisionApproved) = false := by simpa using hd
    simp only [hd', Bool.false_eq_true, ↓reduceIte]
    by_cases hr : (st.s.pullRequest.approval.yes && (resetBy (.review rv)).isSome) = true
    · simp only [hr, ↓reduceIte]
      exact ⟨{ yes := false, head := "" }, ⟨rfl, fun _ => Or.inl (Or.inl hm), hl⟩, fun h => (by cases h),
        fun _ _ => rfl⟩
    · simp only [hr, Bool.false_eq_true, ↓reduceIte]
      refine ⟨_, ⟨rfl, fun _ => Or.inl (Or.inl hm), hl⟩, fun h => Or.inl h, fun _ hs => ?_⟩
      simp only [Bool.and_eq_true, hs, and_true] at hr
      simpa using hr

/-- `carryLegacyApproval` at `changeOn`'s forward move (the event's pull request in place of `st`'s, the fields the core
alone writes kept): where `carries` holds, the approval reads yes at the head the move starts from; else it is the
approval as it was, and the reviewer's step may run again (`rerunAgain`). -/
theorem carry_frame (st : Stepping) (ti : Nat) (p : PullRequestEvent) {m0 : String} {L : List (List LineStep)}
    (hm : HoldOr m0 st.s.pullRequest.mergerTold) (hl : LinesOk L st.s.tasks) :
    Ak ⟨if carries st.s ti p = true then { yes := true, head := st.s.pullRequest.head } else st.s.pullRequest.approval,
      m0, L⟩
      (carryLegacyApproval { st with s.pullRequest := taken st.s.pullRequest p } ti st.s.pullRequest.head) := by
  generalize hA : (if carries st.s ti p = true then ({ yes := true, head := st.s.pullRequest.head } : Approval)
    else st.s.pullRequest.approval) = A
  unfold carryLegacyApproval taken
  dsimp only
  split
  · next hg =>
    have hc : carries st.s ti p = false := by
      unfold carries
      dsimp only
      rw [hg]
      rfl
    simp only [hc, Bool.false_eq_true, ↓reduceIte] at hA
    subst hA
    exact ⟨rfl, fun _ => Or.inl (Or.inl hm), hl⟩
  · next hg =>
    simp only [Bool.not_eq_true] at hg
    split
    · next hd =>
      have hc : carries st.s ti p = true := by
        unfold carries
        dsimp only
        rw [hg, hd]
        rfl
      simp only [hc, ↓reduceIte] at hA
      subst hA
      simp only [Bool.and_eq_true, beq_iff_eq] at hd
      refine ⟨?_, fun h => by cases h, hl⟩
      exact congrArg (fun h => ({ yes := true, head := h } : Approval)) hd.2
    · next hd =>
      simp only [Bool.not_eq_true] at hd
      have hc : carries st.s ti p = false := by
        unfold carries
        dsimp only
        rw [hg, hd]
        rfl
      simp only [hc, Bool.false_eq_true, ↓reduceIte] at hA
      subst hA
      exact Ak.rerunAgain ⟨rfl, fun _ => Or.inl (Or.inl hm), hl⟩

/-! ## The pull request through the review's own writes

`reviewOn` writes the pull request only through its consumption of the review (`seenBy`, which writes the reviews
consumed) and its writers; the dismissal's loop and `decideEach` write the rows and the linked pull requests. No exit
writes a task. -/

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

/-- A loop of a review's writes over the linked pull requests that keeps the tasks at every pass keeps them. -/
theorem forIn_keeps_tasks {α : Type} (l : List α) (init : Stepping × Nat)
    (f : α → Stepping × Nat → Id (ForInStep (Stepping × Nat))) (T : List Task) (h0 : init.1.s.tasks = T)
    (hf : ∀ a b, b.1.s.tasks = T → (Id.run (f a b)).value.1.s.tasks = T) :
    (forIn l init f).1.s.tasks = T :=
  forIn_inv (fun b : Stepping × Nat => b.1.s.tasks = T) h0 (fun a _ b hb => hf a b hb)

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

theorem decideEach_tasks (st : Stepping) (t : Task) (rv : Review) (d : ReviewDecision) (own : Bool) (li : Nat)
    (linked : Bool) (entry : Run) : (decideEach st t rv d own li linked entry).s.tasks = st.s.tasks := by
  unfold decideEach
  simp only [Id.run, id_pure, id_bind, id_run]
  split
  · split <;>
    · apply forIn_keeps_tasks _ _ _ _ rfl
      intro a b hb
      dsimp only
      split <;> exact hb
  · apply forIn_keeps_tasks _ _ _ _ rfl
    intro a b hb
    dsimp only
    split <;> exact hb

/-- What a review event may leave of the approval of `st`, a stepping whose mark is `m0`: an approval `A'` of the frame
of `m0` and the lines `L`, which reads yes only where `st`'s did, or the review approves the head of the task's pull
request. -/
def RvOk (st : Stepping) (rv : Review) (m0 : String) (L : List (List LineStep)) (x : Stepping) : Prop :=
  ∃ A', Ak ⟨A', m0, L⟩ x ∧ (A'.yes = true → st.s.pullRequest.approval.yes = true ∨
    rv.state = DecisionApproved ∧ rv.head ≠ "" ∧ rv.head = st.s.pullRequest.head)

theorem rvOk_ite {st : Stepping} {rv : Review} {m0 : String} {L : List (List LineStep)} {c : Prop} [Decidable c]
    {a b : Stepping} (ha : c → RvOk st rv m0 L a) (hb : ¬ c → RvOk st rv m0 L b) :
    RvOk st rv m0 L (if c then a else b) := by
  by_cases h : c
  · simp only [h, ↓reduceIte]
    exact ha h
  · simp only [h, ↓reduceIte]
    exact hb h

theorem rvOk_mono {st : Stepping} {rv : Review} {m0 : String} {L : List (List LineStep)} {x y : Stepping}
    (h : RvOk st rv m0 L x) (hk : ∀ A, Ak A x → Ak A y) : RvOk st rv m0 L y := by
  obtain ⟨A', hA, himp⟩ := h
  exact ⟨A', hk _ hA, himp⟩

theorem rvOk_keep {st : Stepping} {rv : Review} {m0 : String} {L : List (List LineStep)} {x : Stepping}
    (ha : x.s.pullRequest.approval = st.s.pullRequest.approval) (hm : x.s.pullRequest.mergerTold = m0)
    (hl : LinesOk L x.s.tasks) : RvOk st rv m0 L x :=
  ⟨_, ak_exact ha hm hl, fun h => Or.inl (ha ▸ h)⟩

theorem rvOk_resetOn {st : Stepping} {rv : Review} {m0 : String} {L : List (List LineStep)} (X : Stepping) (ti : Nat)
    (x : OwnEvent) (ha : X.s.pullRequest.approval = st.s.pullRequest.approval) (hm : X.s.pullRequest.mergerTold = m0)
    (hl : LinesOk L X.s.tasks) : RvOk st rv m0 L (resetOn X ti x) := by
  obtain ⟨A', hA, hs, hn⟩ := resetOn_frame X ti x (m0 := m0) (Or.inl hm) hl
  refine ⟨A', hA, fun h => ?_⟩
  cases hx : (resetBy x).isSome
  · rw [hn hx, ha] at h
    exact Or.inl h
  · rw [hs hx] at h
    cases h

theorem rvOk_startApproval {st : Stepping} {rv : Review} {m0 : String} {L : List (List LineStep)} (X : Stepping)
    (d : ReviewDecision) (ha : X.s.pullRequest.approval = st.s.pullRequest.approval)
    (hm : X.s.pullRequest.mergerTold = m0) (hh : X.s.pullRequest.head = st.s.pullRequest.head)
    (hl : LinesOk L X.s.tasks) (hd : d.state = DecisionApproved → rv.state = DecisionApproved ∧ d.head = rv.head) :
    RvOk st rv m0 L (startApproval X d rv) := by
  obtain ⟨A', hA, himp, -⟩ := startApproval_frame X d rv (m0 := m0) (Or.inl hm) hl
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

/-- The dismissal's loop over the linked pull requests keeps the tasks. -/
theorem dismissal_loop_tasks (st : Stepping) (rv : Review) (init : Stepping × Nat)
    (h0 : init.1.s.tasks = st.s.tasks) :
    (forIn (m := Id) st.s.linked init fun other (r : Stepping × Nat) =>
      if (other.decision.review == rv.id) = true then
        ForInStep.yield ({ r.1 with s.linked := r.1.s.linked.set r.2 { other with decision := takenBack other.decision } },
          r.2 + 1)
      else ForInStep.yield (r.1, r.2 + 1)).1.s.tasks = st.s.tasks :=
  forIn_keeps_tasks _ _ _ _ h0 (fun _ b hb => by dsimp only; split <;> exact hb)

/-- What the review event leaves of the approval: the approval it read, or a write of `resetOn` or `startApproval`. It
reads yes only where it read yes, or the review approves the head of the task's pull request. The proof splits on
whether the review is of the task's own pull request, so the review's consumption is one write, and closes each exit of
`reviewOn` with the one lemma of its writer; no exit writes a task. Since c2101c3a `reviewOn` has no branch for a
review outside the round (`roundEvent` refuses it). -/
theorem reviewOn_frame (st : Stepping) (ti : Nat) (rv : Review) {m0 : String} {L : List (List LineStep)}
    (hm : st.s.pullRequest.mergerTold = m0) (hl : LinesOk L st.s.tasks) : RvOk st rv m0 L (reviewOn st ti rv) := by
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
      | with_reducible exact rvOk_keep rfl hm hl
      | with_reducible exact rvOk_keep hsb hsm hl
      | with_reducible exact (rvOk_resetOn _ ti _ (congrArg PullRequest.approval (dismissal_loop_pr st rv _ rfl))
          ((congrArg PullRequest.mergerTold (dismissal_loop_pr st rv _ rfl)).trans hm)
          (linesOk_eq (dismissal_loop_tasks st rv _ rfl) hl))
      | with_reducible exact (rvOk_startApproval _ _
          ((congrArg PullRequest.approval (decideEach_pr _ _ _ _ _ _ _ _)).trans hsb)
          ((congrArg PullRequest.mergerTold (decideEach_pr _ _ _ _ _ _ _ _)).trans hsm)
          ((congrArg PullRequest.head (decideEach_pr _ _ _ _ _ _ _ _)).trans hsh)
          (linesOk_eq (decideEach_tasks _ _ _ _ _ _ _ _) hl)
          (fun h => by with_unfolding_all exact ⟨h, rfl⟩))
      | with_reducible exact (rvOk_keep ((congrArg PullRequest.approval (decideEach_pr _ _ _ _ _ _ _ _)).trans hsb)
          ((congrArg PullRequest.mergerTold (decideEach_pr _ _ _ _ _ _ _ _)).trans hsm)
          (linesOk_eq (decideEach_tasks _ _ _ _ _ _ _ _) hl))
  · have hf : (st.s.pullRequest.state != "" && rv.repo == st.s.pullRequest.repo &&
        rv.number == st.s.pullRequest.number) = false := by simpa using ho
    simp only [hf, Id.run, id_pure, id_bind, id_run, Bool.not_false, Bool.true_and, Bool.false_and,
      Bool.false_eq_true, ↓reduceIte]
    repeat' (with_reducible apply rvOk_ite <;> intro _)
    all_goals first
      | with_reducible exact rvOk_keep rfl hm hl
      | with_reducible exact (rvOk_keep (congrArg PullRequest.approval (dismissal_loop_pr st rv _ rfl))
          ((congrArg PullRequest.mergerTold (dismissal_loop_pr st rv _ rfl)).trans hm)
          (linesOk_eq (dismissal_loop_tasks st rv _ rfl) hl))
      | with_reducible exact (rvOk_startApproval _ _ (congrArg PullRequest.approval (decideEach_pr _ _ _ _ _ _ _ _))
          ((congrArg PullRequest.mergerTold (decideEach_pr _ _ _ _ _ _ _ _)).trans hm)
          (congrArg PullRequest.head (decideEach_pr _ _ _ _ _ _ _ _))
          (linesOk_eq (decideEach_tasks _ _ _ _ _ _ _ _) hl)
          (fun h => by with_unfolding_all exact ⟨h, rfl⟩))
      | with_reducible exact (rvOk_keep (congrArg PullRequest.approval (decideEach_pr _ _ _ _ _ _ _ _))
          ((congrArg PullRequest.mergerTold (decideEach_pr _ _ _ _ _ _ _ _)).trans hm)
          (linesOk_eq (decideEach_tasks _ _ _ _ _ _ _ _) hl))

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

/-- The round of the task the event `p` names stands, or the task is held from its round's place: since S3's Go
c2101c3a `roundEvent` applies a review there only (`core/workflow/approval.go:621-623`). -/
def RoundReached (s : State) (p : PullRequestEvent) : Prop :=
  (roundStands (s.tasks.getD (taskIndex s.tasks p.task).1 default) ||
    roundHeld (s.tasks.getD (taskIndex s.tasks p.task).1 default)) = true

/-- The reset events of R13 (v117, the owner's answer to D7) as an event of the copy carries them, for a task of the
state: a change of the task's own pull request that `resetBy` names (a head change without a forward merge of main), no
fact only the review round reads of a task whose round neither stands nor is held (`roundSkips`: `roundEvent` changes
nothing there) and no expiry of a deferred merge-state read; a dismissal of a review of it, or a request for changes of
it that decides (R27), where its round stands or is held. Restated for S3's Go c2101c3a (old form: no
`CauseDeferredReviewExpired` conjunct and no `RoundReached` conjunct): the expiry of a deferred read changes nothing but
the owner's notice (`core/workflow/approval.go:609-616`), and a review where no round stands or is held changes nothing
(`approval.go:621-623`); `Faults/ApprovalBool.lean` refutes the old form on the copy (`reset_reads_no_old_false`,
`reset_reads_no_expiry_old_false`). -/
def ResetEvent (s : State) (e : Event) : Prop :=
  e.kind = EventPullRequest ∧ (taskIndex s.tasks e.pullRequest.task).2 = true ∧
  ((e.pullRequest.cause ≠ CauseReview ∧ e.pullRequest.cause ≠ CauseDeferredReviewExpired ∧
      State.ownsPullRequest s e.pullRequest.pullRequest = true ∧
      (resetBy (.change s.pullRequest e.pullRequest.pullRequest e.pullRequest.newWork)).isSome = true ∧
      roundSkips s e.pullRequest = false) ∨
    (e.pullRequest.cause = CauseReview ∧ OwnReview s e.pullRequest.review ∧ RoundReached s e.pullRequest ∧
      (e.pullRequest.review.state = "dismissed" ∧ e.pullRequest.review.id ≠ 0 ∨
        e.pullRequest.review.state = DecisionChangesRequested ∧
          Decides s (taskIndex s.tasks e.pullRequest.task).1 e.pullRequest.review)))

/-- S3's Go c2101c3a's legacy carry at the event `e` of a step from `s` (Go `carryLegacyApproval`,
`core/workflow/approval.go:531-550`, called at `:512-514`): a change of the task's own pull request, by a cause other
than a review, the gate's own event or the expiry of a deferred read, that no guard of a fact only the round reads
skips, that carries no new work and moves the head, where `carries` holds: the task stands at its merge on a line with a
reviewer's step, the pull request is open, no approval reads yes, none was ever reset, no rerun is owed, and the
reviewer's row recorded an approval of exactly the head the move starts from. -/
def LegacyCarry (s : State) (e : Event) : Prop :=
  e.kind = EventPullRequest ∧ e.pullRequest.cause ≠ CauseReview ∧ e.pullRequest.cause ≠ "" ∧
    e.pullRequest.cause ≠ CauseDeferredReviewExpired ∧ (taskIndex s.tasks e.pullRequest.task).2 = true ∧
    State.ownsPullRequest s e.pullRequest.pullRequest = true ∧ roundSkips s e.pullRequest = false ∧
    e.pullRequest.newWork = false ∧ e.pullRequest.pullRequest.head ≠ s.pullRequest.head ∧
    carries s (taskIndex s.tasks e.pullRequest.task).1 e.pullRequest = true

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
  (hk ⟨x.s.pullRequest.approval, x.s.pullRequest.mergerTold, x.s.tasks.map (·.line)⟩
    (ak_exact rfl rfl (linesOk_self x.s))).1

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
    obtain ⟨A', hA, hs, -⟩ := resetOn_frame X ti (.review rv) (m0 := X.s.pullRequest.mergerTold)
      (L := X.s.tasks.map (·.line)) (Or.inl rfl) (linesOk_self X.s)
    unfold NoOk
    rw [hA.1]
    exact hs hsome
  have hstart : ∀ (X : Stepping) (d : ReviewDecision), d.state ≠ DecisionApproved →
      NoOk (startApproval X d rv) := fun X d hd => by
    obtain ⟨A', hA, -, h3⟩ := startApproval_frame X d rv (m0 := X.s.pullRequest.mergerTold)
      (L := X.s.tasks.map (·.line)) (Or.inl rfl) (linesOk_self X.s)
    unfold NoOk
    rw [hA.1]
    exact h3 hd hsome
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

/-- `resetOn` of the change of the task's own pull request from `old` to the stepping's: the approval is cleared where it
read yes and the change is a reset event, else as it was. -/
theorem resetOn_change_frame (X : Stepping) (ti : Nat) (old : PullRequest) (w : Bool) {m0 : String}
    {L : List (List LineStep)} (hm : HoldOr m0 X.s.pullRequest.mergerTold) (ha : X.s.pullRequest.approval = old.approval)
    (hl : LinesOk L X.s.tasks) :
    Ak ⟨if ((resetBy (.change old X.s.pullRequest w)).isSome && old.approval.yes) = true then
        { yes := false, head := "" } else old.approval, m0, L⟩ (resetOn X ti (.change old X.s.pullRequest w)) := by
  unfold resetOn
  cases hr : resetBy (.change old X.s.pullRequest w) with
  | none => exact ⟨ha, fun _ => Or.inl (Or.inl hm), hl⟩
  | some v =>
    obtain ⟨why, testing⟩ := v
    dsimp only
    by_cases hy : old.approval.yes = true
    · have hx : X.s.pullRequest.approval.yes = true := by rw [ha]; exact hy
      have h := resetApproval_frame X ti why (stalePlaces X.s (X.s.tasks.getD ti default) testing) testing hm hl
      simp only [hx, ↓reduceIte] at h
      simp only [Option.isSome_some, Bool.true_and, hy, hx, ↓reduceIte]
      exact h
    · have hn : old.approval.yes = false := by simpa using hy
      have hx : X.s.pullRequest.approval.yes = false := by rw [ha]; exact hn
      simp only [Option.isSome_some, Bool.true_and, hn, hx, Bool.false_eq_true, ↓reduceIte]
      refine ak_ite (Ak.rerunAgain (ak_ite ?_ ?_)) ?_
      all_goals exact ⟨ha, fun _ => Or.inl (Or.inl hm), hl⟩

/-- A change of a pull request (any cause but a review): the approval `changedOn` leaves on the task's own pull request
where the event reaches it, else the approval as it was; the merger's mark is the input's, a hold where it reads no, or
a merge on a line with no reviewer's step; the tasks stand on the input's lines. -/
theorem changeOn_frame (st : Stepping) (ti : Nat) (p : PullRequestEvent) {m0 : String} {L : List (List LineStep)}
    (hm : HoldOr m0 st.s.pullRequest.mergerTold) (hl : LinesOk L st.s.tasks) :
    Ak ⟨if State.ownsPullRequest st.s p.pullRequest = true then changedOn st.s ti p else st.s.pullRequest.approval,
      m0, L⟩ (changeOn st ti p) := by
  unfold changeOn
  simp only [Id.run, id_pure, id_bind, id_run]
  split
  · apply Ak.tellMerger
    unfold changedOn
    split
    · rename_i hw
      have hr : resetBy (.change st.s.pullRequest p.pullRequest p.newWork) =
          resetBy (.change st.s.pullRequest (taken st.s.pullRequest p) true) := by
        rw [hw]; rfl
      unfold changed
      rw [hr]
      exact resetOn_change_frame _ ti st.s.pullRequest true hm rfl hl
    · by_cases hh : (st.s.pullRequest.head != p.pullRequest.head) = true
      · rw [if_pos hh]
        simp only [hh, Bool.true_and]
        exact carry_frame st ti p hm hl
      · rw [if_neg hh]
        simp only [Bool.not_eq_true] at hh
        simp only [hh, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
        exact ⟨rfl, fun _ => Or.inl (Or.inl hm), hl⟩
  · split <;> exact ⟨rfl, fun _ => Or.inl (Or.inl hm), hl⟩

/-- The gate's own event as the frame reads it: `changed` on the task's own pull request, else nothing. -/
theorem pullRequestEvent_kept (s : State) (t : Core.Time) (p : PullRequestEvent) :
    KeptAs ⟨if State.ownsPullRequest s p.pullRequest = true then changed s.pullRequest p else s.pullRequest.approval,
      s.pullRequest.mergerTold, s.tasks.map (·.line)⟩ (pullRequestEvent s t p) := by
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
    exact ⟨rfl, fun _ => Or.inl (Or.inl rfl), linesOk_self s⟩

/-- The expiry of a deferred merge-state read (`CauseDeferredReviewExpired`) keeps the approval: it tells the owner
why a standing round is stuck, and changes nothing else (Go `roundEvent`, `core/workflow/approval.go:609-616` at
c2101c3a). -/
theorem roundEvent_expiry (s : State) (t : Core.Time) (p : PullRequestEvent) (hx : p.cause = CauseDeferredReviewExpired) :
    KeptAs ⟨s.pullRequest.approval, s.pullRequest.mergerTold, s.tasks.map (·.line)⟩ (roundEvent s t p) := by
  have h0 : Ak ⟨s.pullRequest.approval, s.pullRequest.mergerTold, s.tasks.map (·.line)⟩
      { s, effects := [], «at» := t } := ak_init s t
  unfold roundEvent
  cases hti : taskIndex s.tasks p.task with
  | mk ti found =>
    cases found
    · simp only [Bool.not_false, ↓reduceIte, Id.run, id_pure, id_run]
      exact ⟨rfl, fun _ => Or.inl (Or.inl rfl), linesOk_self s⟩
    · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, Id.run, id_pure, id_bind, id_run, hx,
        beq_self_eq_true]
      split
      · exact keptAs_of (Ak.tellDeferredReviewExpired h0)
      · exact ⟨rfl, fun _ => Or.inl (Or.inl rfl), linesOk_self s⟩

/-- The widened event of a change (any cause but a review or the expiry of a deferred read, `roundEvent`) that the
round's guard does not skip (`roundSkips`): the gate's own event at implementing, else `changeOn` and the round's
settle; both leave `changedOn`, since `carries` fails off the merge. -/
theorem roundEvent_change_read (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : p.cause ≠ CauseReview)
    (hx : p.cause ≠ CauseDeferredReviewExpired) (hk : roundSkips s p = false) :
    KeptAs ⟨if State.ownsPullRequest s p.pullRequest = true ∧ (taskIndex s.tasks p.task).2 = true then
        changedOn s (taskIndex s.tasks p.task).1 p else s.pullRequest.approval, s.pullRequest.mergerTold,
        s.tasks.map (·.line)⟩ (roundEvent s t p) := by
  have hcb : (p.cause == CauseReview) = false := by simpa using hc
  have hxb : (p.cause == CauseDeferredReviewExpired) = false := by simpa using hx
  unfold roundSkips at hk
  unfold roundEvent
  cases hti : taskIndex s.tasks p.task with
  | mk ti found =>
    simp only [hti] at hk
    cases found
    · simp only [Bool.not_false, ↓reduceIte, Id.run, id_pure, id_run, Bool.false_eq_true, and_false]
      exact ⟨rfl, fun _ => Or.inl (Or.inl rfl), linesOk_self s⟩
    · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, Id.run, id_pure, id_bind, id_run, hcb, hxb,
        Bool.false_or, hk, bne_iff_ne, ne_eq, and_true, Bool.and_true]
      by_cases hs : (standing (s.tasks.getD ti default) == Implementing && p.cause != CauseReview) = true
      · simp only [hs, ↓reduceIte]
        have hI : standing (s.tasks.getD ti default) ≠ Merging := by
          simp only [Bool.and_eq_true, beq_iff_eq] at hs
          rw [hs.1]
          decide
        rw [changedOn_off_merge hI]
        exact pullRequestEvent_kept s t p
      · simp only [hs, ↓reduceIte, Bool.false_eq_true]
        have h := changeOn_frame { s, effects := [], «at» := t } ti p (m0 := s.pullRequest.mergerTold)
          (L := s.tasks.map (·.line)) (Or.inl rfl) (linesOk_self s)
        exact keptAs_of (ak_ite h (Ak.roundAfter h))

/-- The widened event of a change (any cause but a review, `roundEvent`): nothing where the round's guard skips it
(`roundSkips`, a fact only the round reads where no round stands or is held) or where it is the expiry of a deferred
read, else `roundEvent_change_read`. Restated for Go 8b3e3a2f (old form: the condition `owns ∧ found`) and for S3's Go
c2101c3a (old form: no `CauseDeferredReviewExpired` conjunct, and `changed` in place of `changedOn`): the expiry
changes nothing but the owner's notice, and a forward move carries the legacy approval. -/
theorem roundEvent_change (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : p.cause ≠ CauseReview) :
    KeptAs ⟨if State.ownsPullRequest s p.pullRequest = true ∧ (taskIndex s.tasks p.task).2 = true ∧
        roundSkips s p = false ∧ p.cause ≠ CauseDeferredReviewExpired then
        changedOn s (taskIndex s.tasks p.task).1 p else s.pullRequest.approval, s.pullRequest.mergerTold,
        s.tasks.map (·.line)⟩ (roundEvent s t p) := by
  by_cases hx : p.cause = CauseDeferredReviewExpired
  · rw [ite_eq_right fun h' => h'.2.2.2 hx]
    exact roundEvent_expiry s t p hx
  cases hk : roundSkips s p
  · have h := roundEvent_change_read s t p hc hx hk
    by_cases ho : State.ownsPullRequest s p.pullRequest = true ∧ (taskIndex s.tasks p.task).2 = true
    · rw [ite_eq_left ho] at h
      rw [ite_eq_left ⟨ho.1, ho.2, rfl, hx⟩]
      exact h
    · rw [ite_eq_right ho] at h
      rw [ite_eq_right fun h' => ho ⟨h'.1, h'.2.1⟩]
      exact h
  · rw [roundEvent_skips hk, ite_eq_right fun h' => Bool.noConfusion h'.2.2.1]
    exact ⟨rfl, fun _ => Or.inl (Or.inl rfl), linesOk_self s⟩

/-- The output of a change of a pull request as the frame reads it. Restated for Go 8b3e3a2f (old form: the condition
`owns ∧ (cause = "" ∨ found)`) and for S3's Go c2101c3a (old form: no `CauseDeferredReviewExpired` conjunct, and
`changed` in place of `changedBy`): a fact only the round reads where no round stands or is held changes nothing, the
expiry of a deferred read changes nothing but the owner's notice, and a forward move carries the legacy approval. -/
theorem pullRequestStep_change (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : p.cause ≠ CauseReview) :
    KeptAs ⟨if State.ownsPullRequest s p.pullRequest = true ∧ (p.cause = "" ∨ (taskIndex s.tasks p.task).2 = true) ∧
        roundSkips s p = false ∧ p.cause ≠ CauseDeferredReviewExpired then changedBy s p
        else s.pullRequest.approval, s.pullRequest.mergerTold, s.tasks.map (·.line)⟩ (pullRequestStep s t p) := by
  unfold pullRequestStep
  by_cases hc0 : p.cause = ""
  · have hk : roundSkips s p = false := by
      unfold roundSkips
      rw [hc0, roundOnly_gate, Bool.false_and, Bool.false_and]
    have hx : p.cause ≠ CauseDeferredReviewExpired := by rw [hc0]; decide
    have hc0b : (p.cause == "") = true := by simpa using hc0
    have hb : changedBy s p = changed s.pullRequest p := by
      unfold changedBy
      rw [if_pos hc0]
    rw [ite_eq_left hc0b]
    have h := pullRequestEvent_kept s t p
    by_cases ho : State.ownsPullRequest s p.pullRequest = true
    · rw [ite_eq_left ho] at h
      rw [ite_eq_left ⟨ho, Or.inl hc0, hk, hx⟩, hb]
      exact h
    · rw [ite_eq_right ho] at h
      rw [ite_eq_right fun h' => ho h'.1]
      exact h
  · have hc0' : ¬ (p.cause == "") = true := by simpa using hc0
    have hb : changedBy s p = changedOn s (taskIndex s.tasks p.task).1 p := by
      unfold changedBy
      rw [if_neg hc0]
    rw [ite_eq_right hc0']
    have h := roundEvent_change s t p hc
    by_cases ho : State.ownsPullRequest s p.pullRequest = true ∧ (taskIndex s.tasks p.task).2 = true ∧
        roundSkips s p = false ∧ p.cause ≠ CauseDeferredReviewExpired
    · rw [ite_eq_left ho] at h
      rw [ite_eq_left ⟨ho.1, Or.inr ho.2.1, ho.2.2.1, ho.2.2.2⟩, hb]
      exact h
    · rw [ite_eq_right ho] at h
      rw [ite_eq_right fun h' => ho ⟨h'.1, h'.2.1.resolve_left hc0, h'.2.2.1, h'.2.2.2⟩]
      exact h

/-- The widened event of a review: the state as it was where the event names no task or the task's round neither stands
nor is held, else `reviewOn` and the round's settle. Restated for S3's Go c2101c3a (old form: the first disjunct only
where the event names no task): a review where no round stands or is held changes nothing
(`core/workflow/approval.go:621-623`). -/
theorem roundEvent_review (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : p.cause = CauseReview) :
    ((taskIndex s.tasks p.task).2 = false ∨ ¬ RoundReached s p) ∧ roundEvent s t p = (s, []) ∨
      (taskIndex s.tasks p.task).2 = true ∧ RoundReached s p ∧ ∃ X : Stepping,
        (roundEvent s t p).1 = X.s ∧
        ∀ A : Frame, Ak A (reviewOn { s, effects := [], «at» := t } (taskIndex s.tasks p.task).1 p.review) → Ak A X := by
  have hxb : (CauseReview == CauseDeferredReviewExpired) = false := by decide
  have hib : (CauseReview != CauseReview) = false := by decide
  unfold roundEvent
  cases hti : taskIndex s.tasks p.task with
  | mk ti found =>
    cases found
    · left
      simp only [Bool.not_false, ↓reduceIte, Id.run, id_pure, id_run]
      first
        | exact ⟨Or.inl rfl, rfl⟩
        | exact ⟨Or.inl trivial, trivial⟩
        | exact ⟨Or.inl rfl, trivial⟩
        | exact ⟨Or.inl trivial, rfl⟩
        | simp
    · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, Id.run, id_pure, id_bind, id_run, hc, hxb,
        roundOnly_review, beq_self_eq_true, Bool.true_or, Bool.true_and, hib, Bool.and_false]
      by_cases hr : (roundStands (s.tasks.getD ti default) || roundHeld (s.tasks.getD ti default)) = true
      · have hn : (!roundStands (s.tasks.getD ti default) && !roundHeld (s.tasks.getD ti default)) = false := by
          revert hr
          cases roundStands (s.tasks.getD ti default) <;> cases roundHeld (s.tasks.getD ti default) <;> simp
        simp only [hn, Bool.false_eq_true, ↓reduceIte]
        right
        refine ⟨by first | trivial | rfl, by unfold RoundReached; rw [hti]; exact hr, _, rfl, fun A h => ?_⟩
        exact ak_ite h (Ak.roundAfter h)
      · have hn : (!roundStands (s.tasks.getD ti default) && !roundHeld (s.tasks.getD ti default)) = true := by
          revert hr
          cases roundStands (s.tasks.getD ti default) <;> cases roundHeld (s.tasks.getD ti default) <;> simp
        simp only [hn, ↓reduceIte]
        left
        have hR : ¬ RoundReached s p := by unfold RoundReached; rw [hti]; exact hr
        first
          | exact ⟨Or.inr hR, rfl⟩
          | exact ⟨Or.inr hR, trivial⟩
          | exact ⟨hR, rfl⟩
          | exact ⟨hR, trivial⟩
          | simp [hR]

theorem pullRequestStep_review (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : p.cause = CauseReview) :
    ∃ A', KeptAs ⟨A', s.pullRequest.mergerTold, s.tasks.map (·.line)⟩ (pullRequestStep s t p) ∧
      (A'.yes = true → s.pullRequest.approval.yes = true ∨
        p.review.state = DecisionApproved ∧ p.review.head ≠ "" ∧ p.review.head = s.pullRequest.head) := by
  have hc0 : (p.cause == "") = false := by rw [hc]; decide
  unfold pullRequestStep
  simp only [hc0, Bool.false_eq_true, ↓reduceIte]
  rcases roundEvent_review s t p hc with ⟨-, he⟩ | ⟨-, -, X, hX, hA⟩
  · rw [he]
    exact ⟨_, ⟨rfl, fun _ => Or.inl (Or.inl rfl), linesOk_self s⟩, fun h => Or.inl h⟩
  · obtain ⟨A', hR, himp⟩ := reviewOn_frame { s, effects := [], «at» := t } (taskIndex s.tasks p.task).1 p.review
      (m0 := s.pullRequest.mergerTold) (L := s.tasks.map (·.line)) rfl (linesOk_self s)
    have hK := hA _ hR
    exact ⟨A', by unfold KeptAs; rw [hX]; exact hK, himp⟩

theorem step_pull (s : State) (e : Event) (hk : e.kind = EventPullRequest) :
    step s e = pullRequestStep s e.«at» e.pullRequest := by
  unfold step
  simp [hk, EventPullRequest, EventReport, EventDelivered]

/-- Every step leaves an approval `A'` of the frame of the step's input's mark and lines: where it reads no, the merger
was told only to hold, or to merge a line of the input with no reviewer's step. -/
theorem step_frame (s : State) (e : Event) :
    ∃ A', KeptAs ⟨A', s.pullRequest.mergerTold, s.tasks.map (·.line)⟩ (step s e) := by
  by_cases hk : e.kind = EventPullRequest
  · rw [step_pull s e hk]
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

/-- (1) INFRA-3570 spec v117, R13 and A8, as S3's Go c2101c3a reads them (`tellMerger`,
`core/workflow/approval.go:150` and `:156`): a merge of a head happens only when the approval reads yes, or on a line
with no reviewer's step, which no review approves. A step that newly tells the merger to merge the head leaves the
approval reading yes, or a task of the input stands on a line with no reviewer's step. Restated for c2101c3a (old form:
the approval reads yes, with no exception; `Faults/ApprovalBool.merges_only_on_yes_old_false`). -/
theorem step_merges_only_on_yes (s : State) (e : Event)
    (hnew : (step s e).1.pullRequest.mergerTold ≠ s.pullRequest.mergerTold)
    (hmerge : (step s e).1.pullRequest.mergerTold = "merge@" ++ (step s e).1.pullRequest.head) :
    (step s e).1.pullRequest.approval.yes = true ∨ ∃ t ∈ s.tasks, noReviewerStep t.line := by
  obtain ⟨A', ha, hm, -⟩ := step_frame s e
  rw [ha]
  cases hy : A'.yes
  · rcases hm hy with (h | ⟨h, hh⟩) | ⟨-, l, hl, hn⟩
    · exact absurd h hnew
    · rw [hmerge] at hh
      exact absurd hh.symm (hold_ne_merge _ _)
    · obtain ⟨t, ht, rfl⟩ := List.mem_map.mp hl
      exact Or.inr ⟨t, ht, hn⟩
  · exact Or.inl rfl

/-- (2) R13 (v117, D7): a reset event leaves the approval reading no. -/
theorem step_reset_reads_no (s : State) (e : Event) (h : ResetEvent s e) :
    (step s e).1.pullRequest.approval.yes = false := by
  obtain ⟨hk, hf, hr⟩ := h
  rw [step_pull s e hk]
  rcases hr with ⟨hc, hx, ho, hreset, hsk⟩ | ⟨hc, ho, hround, hrv⟩
  · rw [(pullRequestStep_change s e.«at» e.pullRequest hc).1]
    rw [ite_eq_left ⟨ho, Or.inr hf, hsk, hx⟩]
    exact changedBy_no hreset
  · have hc0 : (e.pullRequest.cause == "") = false := by rw [hc]; decide
    unfold pullRequestStep
    simp only [hc0, Bool.false_eq_true, ↓reduceIte]
    rcases roundEvent_review s e.«at» e.pullRequest hc with ⟨hn, -⟩ | ⟨-, -, X, hX, hA⟩
    · rcases hn with hn | hn
      · rw [hf] at hn; cases hn
      · exact absurd hround hn
    · have hR := reviewOn_reset s e.«at» _ e.pullRequest.review ho hrv
      have hK := hA _ (ak_exact rfl rfl (linesOk_self _))
      rw [hX, hK.1]
      exact hR

/-- (2) R13 (v117, D7): an approval that reads no reads yes after a step only where the step's event is a review that
approves the head of the task's pull request, or, since S3's Go c2101c3a, the legacy carry of a pre-upgrade approval
(`LegacyCarry`). With `step_reset_reads_no`: after a reset event the approval stays no until such a review, since a
reset writes why (`resetWhy`), which the carry refuses. Restated for c2101c3a (old form: the first disjunct only;
`Faults/ApprovalBool.yes_only_by_review_old_false`). -/
theorem step_yes_only_by_approving_review (s : State) (e : Event) (hno : s.pullRequest.approval.yes = false)
    (hyes : (step s e).1.pullRequest.approval.yes = true) :
    e.kind = EventPullRequest ∧ e.pullRequest.cause = CauseReview ∧
      e.pullRequest.review.state = DecisionApproved ∧ e.pullRequest.review.head ≠ "" ∧
      e.pullRequest.review.head = s.pullRequest.head ∨ LegacyCarry s e := by
  by_cases hk : e.kind = EventPullRequest
  · rw [step_pull s e hk] at hyes
    by_cases hc : e.pullRequest.cause = CauseReview
    · obtain ⟨A', hK, himp⟩ := pullRequestStep_review s e.«at» e.pullRequest hc
      rw [hK.1] at hyes
      rcases himp hyes with h | ⟨h1, h2, h3⟩
      · rw [hno] at h; cases h
      · exact Or.inl ⟨hk, hc, h1, h2, h3⟩
    · rw [(pullRequestStep_change s e.«at» e.pullRequest hc).1] at hyes
      split at hyes
      · rename_i hcond
        rcases changedBy_yes hyes with h | ⟨hc0, hw, hh, hcar⟩
        · rw [hno] at h; cases h
        · exact Or.inr ⟨hk, hc, hc0, hcond.2.2.2, hcond.2.1.resolve_left hc0, hcond.1, hcond.2.2.1, hw, hh, hcar⟩
      · rw [hno] at hyes; cases hyes
  · rw [step_approval_kept_off_pull s e hk, hno] at hyes
    cases hyes

/-- (3) R13 (v117, D7): a change with no new work, a merge of main extra edits included, leaves the approval as it was,
or, since S3's Go c2101c3a, carries a pre-upgrade approval to yes at the head the move starts from (`LegacyCarry`).
Restated for c2101c3a (old form: the approval as it was, with no exception;
`Faults/ApprovalBool.merge_of_main_keeps_old_false`). -/
theorem step_merge_of_main_keeps (s : State) (e : Event) (hk : e.kind = EventPullRequest)
    (hc : e.pullRequest.cause ≠ CauseReview) (hw : e.pullRequest.newWork = false) :
    (step s e).1.pullRequest.approval = s.pullRequest.approval ∨
      LegacyCarry s e ∧ (step s e).1.pullRequest.approval = { yes := true, head := s.pullRequest.head } := by
  rw [step_pull s e hk, (pullRequestStep_change s e.«at» e.pullRequest hc).1]
  split
  · rename_i hcond
    rcases changedBy_work hw with h | ⟨hc0, hh, hcar, h⟩
    · exact Or.inl h
    · exact Or.inr ⟨⟨hk, hc, hc0, hcond.2.2.2, hcond.2.1.resolve_left hc0, hcond.1, hcond.2.2.1, hw, hh, hcar⟩, h⟩
  · exact Or.inl rfl

/-- (3) R13 (v117, D7): a change that leaves the head where it was, a change of the base branch, leaves the approval as
it was. -/
theorem step_base_change_keeps (s : State) (e : Event) (hk : e.kind = EventPullRequest)
    (hc : e.pullRequest.cause ≠ CauseReview) (hh : e.pullRequest.pullRequest.head = s.pullRequest.head) :
    (step s e).1.pullRequest.approval = s.pullRequest.approval := by
  rw [step_pull s e hk, (pullRequestStep_change s e.«at» e.pullRequest hc).1]
  split
  · exact changedBy_same hh
  · rfl

end Workflow.ApprovalBool
