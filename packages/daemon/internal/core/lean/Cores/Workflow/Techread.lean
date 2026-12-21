import Cores.Workflow.Review

/-!
# `Workflow` technical read: the exact copy of `internal/core/workflow/techread.go`
-/

namespace Workflow

def HeadChecksConcluded : String := "concluded"

def technicalReadOwedFor (s : State) (t : Task) (row : Row) (pr : PullRequest) : Bool :=
  !s.outOfWorkflow && standing t == Reviewing && reviewedConflictingHead row pr &&
    !owedMergeForward s pr Reviewing

abbrev technicalReadOwed (s : State) (t : Task) (row : Row) : Bool :=
  technicalReadOwedFor s t row s.pullRequest

def deferredStuck (pr : PullRequest) (row : Row) : DeferredStuck :=
  { repo := pr.repo, number := pr.number, head := pr.head, record := row.record, version := row.version }

def technicalReadSubject (issue task : String) (place : Int64) : String :=
  s!"{issue}/{task}/{place}/technical-read"

def technicalReadRef (issue : String) (row : Row) : WorkPoint :=
  ⟨ObligationTechnicalRead, technicalReadSubject issue row.task row.place, row.decision.deferred.episode⟩

def openTechnicalRead (st : Stepping) (row : Row) : Stepping × Row :=
  let row := { row with decision.deferred.episode := st.s.lastEffect + 1 }
  let ref := technicalReadRef st.s.issue row
  let obligation : Core.Open :=
    { kind := ref.kind, subject := ref.subject, episode := ref.episode, owner := st.s.owner,
      workLimit := Core.TechnicalReadBound, «until» := 0 }
  ((emit st { (default : Effect) with kind := EffectOpen, «open» := obligation }).2, row)

/-- The same identity is written in the reviewer row and in the work-only Open. -/
theorem open_technical_read_identity (st : Stepping) (row : Row) :
    let (next, waiting) := openTechnicalRead st row
    let episode := st.s.lastEffect + 1
    let subject := technicalReadSubject st.s.issue row.task row.place
    let obligation : Core.Open :=
      { kind := ObligationTechnicalRead, subject, episode, owner := st.s.owner,
        workLimit := Core.TechnicalReadBound, «until» := 0 }
    waiting.decision.deferred.episode = episode ∧ next.s.lastEffect = episode ∧
    next.effects = st.effects ++ [{ (default : Effect) with
      id := episode, kind := EffectOpen, «open» := obligation }] := by
  exact ⟨rfl, rfl, rfl⟩

def forgetTechnicalRead (st : Stepping) (ref : WorkPoint) : Stepping :=
  { st with s.technicalReads := st.s.technicalReads.erase ref }

def closeTechnicalRead (st : Stepping) (row : Row) : Stepping :=
  let ref := technicalReadRef st.s.issue row
  let st := { st with s.rows := putRow st.s.rows (withoutDeferred row) }
  if ref.episode == 0 then st else
    let close : Core.Close := { kind := ref.kind, subject := ref.subject, episode := ref.episode, outcome := Core.Answered }
    (emit (forgetTechnicalRead st ref) { (default : Effect) with kind := EffectClose, close }).2

/-- Answering a deferred read closes precisely its nonzero episode. An unnumbered deferral is
removed from the row without closing any table entry. -/
theorem close_technical_read_identity (st : Stepping) (row : Row) :
    let ref := technicalReadRef st.s.issue row
    let close : Core.Close :=
      { kind := ref.kind, subject := ref.subject, episode := ref.episode, outcome := Core.Answered }
    (closeTechnicalRead st row).effects = st.effects ++
      (if ref.episode = 0 then [] else [{ (default : Effect) with
        id := st.s.lastEffect + 1, kind := EffectClose, close }]) := by
  by_cases h : (technicalReadRef st.s.issue row).episode = 0 <;>
    simp [closeTechnicalRead, forgetTechnicalRead, emit, h]

def answerTechnicalRead (st : Stepping) (task : String) (observed : PullRequest) : Stepping :=
  if observed.mergeability != MergeabilityMergeable &&
      !(conflictRound observed && observed.mergeability == MergeabilityConflicting &&
        observed.headChecks == HeadChecksConcluded) then st
  else st.s.rows.foldl (fun st row =>
    if row.task == task && row.role == Reviewer && row.decision.deferred != default &&
        deferredFor row observed then closeTechnicalRead st row else st) st

def mootTechnicalRead (st : Stepping) (ref : WorkPoint) : Stepping :=
  let moot : Core.Moot := { kind := ref.kind, subject := ref.subject, episode := ref.episode, by_ := Core.NoLongerWanted }
  (emit (forgetTechnicalRead st ref) { (default : Effect) with kind := EffectMoot, moot }).2

def technicalReadRow (s : State) (ref : WorkPoint) : Option Row :=
  s.rows.find? fun row => row.role == Reviewer && row.decision.deferred.episode == ref.episode &&
    ref.episode != 0 && technicalReadSubject s.issue row.task row.place == ref.subject

def technicalReadTask (s : State) (row : Row) : Task × Bool :=
  let (t, found) := taskOf s.tasks row.task
  if !found || s.outOfWorkflow then (default, false) else
  let (review, hasReview) := stepAt t row.place
  if !hasReview || review.role != Reviewer || review.phase != Reviewing ||
      (t.state != TaskRunning && t.state != TaskHeld) then (default, false) else
  let (current, hasCurrent) := stepAt t t.«at»
  (t, hasCurrent && (t.«at» == row.place || t.«at» < row.place && current.phase == Testing))

/-- `reviewround.IsHead`: forty bytes, each a digit or `a` to `f`. Forty such characters are forty
such bytes, and any other character is no such byte. -/
def isHead (commit : String) : Bool :=
  commit.toList.length == 40 && commit.toList.all fun c => ('0' ≤ c && c ≤ '9') || ('a' ≤ c && c ≤ 'f')

def putReviewRead (reviews : List ReviewRead) (read : ReviewRead) : List ReviewRead :=
  put reviews read fun x y => compare x.claim y.claim

def reviewedHead (s : State) (row : Row) (entry : Run) (r : Report) : Row :=
  if entry.role != r.role || !entry.reviewType || !entry.given || r.entry != entry.entry then row
  else if keepsOneCommit s r.role then
    if r.commit != "" then { row with reviewedHead := r.commit } else row
  else if !isHead r.commit then row
  else { row with reviews := putReviewRead row.reviews { claim := entry.claim, head := r.commit, entry := entry.entry },
                  reviewedHead := r.commit }

end Workflow
