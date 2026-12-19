import Cores.Workflow.CaseRules

/-!
# The rule of a pull request event

doc.go:667-674, its first sentence restated for INFRA-6532's slice S1 (the core derives Own; the event carries none):

> A PullRequest event p at time t changes nothing where p is not Own: p is Own where its pull request is the task's
> own, the one PullRequest holds (PullRequest is held, its State not empty, and p's pull request has its Repo and its
> Number). Otherwise PullRequest becomes p's, the write
> its handler made, and T, the task p.Task names, is judged where it stands in implementing and row, the
> implementer's row at rolePlace(T, implementer), holds a completion (a Commit or a Record): at p's Head equal to
> row's Commit, T moves on as a report's move does, carrying row's report under the implement word, telling Owner
> phase-finished and ending row's run, where the tree does not linger and PullRequest lets an implementation move,
> and MovedAt is t; at another head, where p.Tells and PullRequest is open, notice (pull-request-missing) to Owner.
> Anything else changes nothing more.

INFRA-3570 spec v117, R13, with the owner's answer to D7 (INFRA-3570 ask cb294037), restates "PullRequest
becomes p's": PullRequest becomes p's with the fields the core alone writes kept from the state (its approval, why it
last reset, the merger's mark and the reviews it consumed), and its approval reads no, with why, where it read yes and p
carries new work at a new head (`recorded`). A8 adds a case before T is judged: where T stands off implementing, the
merger is told what PullRequest now reads (`tellsMerger`, the copy's `tellMerger`), so a merge of main at the merge moves
the merger's mark to the new head.

Before S1 the engine computed Own (`ownOfTask`, `workflow/pullrequest.go:525-533`) and the core trusted the flag. The
loader reads PullRequest by the engine's rule (the pull request of the task's applicable run, else the task's own row)
and writes it and the event's pull request under one spelling of the repository wherever the configured renames name
them one repository, so Own is identity: Repo and Number, nothing else.

LEGION's rulings of 2026-12-18, which doc.go does not hold yet, add two cases: at row's Commit a pull request merged
into any branch applies the completion too (15:40Z, `Applies`); where PullRequest is closed without merging, or merged
at another head (`SettledAt`), and the tree does not linger, the event ends the hold as the refusal the completion
would have had (16:29Z and 17:48Z, `refused`).

`PullRequestEventRule stepFn` states this rule over a step function, at every state and every pull request event,
with the whole output of each case, the state and every effect (`PullRequestRules.outcome`).
`pull_request_event_rule` proves that the copy's `step` meets it, and `rule_determines` proves that two step
functions that meet it agree at every pull request event. `PullRequestOwn` states the derived gate alone over every
state (`OwnOnly`) with the table of cases the Go note lists.

The rule uses terms that doc.go defines in other lines, read from doc.go in `CaseRules`: phase(T) is
`CaseRules.phaseOf` (doc.go:409-411), rolePlace(T, role) is `CaseRules.rolePlaceOf` (doc.go:414-415), entry, the run of a
role at a place with the highest Entry, is `CaseRules.runThere` (doc.go:416-417); `CaseRules` proves each equal to the
copy's `standing`, `rolePlace` and `entryRun`. The phase-finished notice and the end of a run are as doc.go:558-559 and
doc.go:596-601 name them, and "moves on as a report's move does" is the copy's `moveOn` (To move on, doc.go:555-566).
This module states from doc.go the task a pull request event names, the implementer's row, when T is judged, when a
pull request lets an implementation move, and each effect the rule names.
-/

namespace Workflow

namespace PullRequestRules

/-- doc.go:667 as restated: p is Own where its pull request is the task's own, the one PullRequest holds: PullRequest
is held (its State is not empty), and p's pull request has its Repo and its Number. -/
def Own (s : State) (p : PullRequestEvent) : Prop :=
  s.pullRequest.state ≠ "" ∧ p.pullRequest.repo = s.pullRequest.repo ∧ p.pullRequest.number = s.pullRequest.number

instance (s : State) (p : PullRequestEvent) : Decidable (Own s p) := by unfold Own; infer_instance

/-- The copy's `ownPullRequest` is `Own`. -/
theorem own_iff (s : State) (p : PullRequestEvent) : Own s p ↔ ownPullRequest s p.pullRequest = true := by
  unfold Own ownPullRequest
  simp [Bool.and_eq_true, bne_iff_ne, beq_iff_eq, and_assoc]

/-- doc.go:668, "T, the task p.Task names": the index in `s.tasks` of the first task with the id `p.task`. -/
def namedTask (s : State) (p : PullRequestEvent) : Option Nat := s.tasks.findIdx? (·.id == p.task)

/-- doc.go:669, "row, the implementer's row at rolePlace(T, implementer)", and doc.go:416, "the zero row where none
is kept". -/
def implementerRow (s : State) (T : Task) : Row :=
  (s.rows.find? fun w => w.task == T.id && w.place == CaseRules.rolePlaceOf T Implementer && w.role == Implementer).getD
    default

/-- doc.go:668-670: T "is judged where it stands in implementing" (phase(T), doc.go:409-411) and row "holds a
completion (a Commit or a Record)". -/
def Judged (T : Task) (row : Row) : Prop :=
  CaseRules.phaseOf T = Implementing ∧ (row.commit ≠ "" ∨ row.record ≠ "")

instance (T : Task) (row : Row) : Decidable (Judged T row) := by unfold Judged; infer_instance

/-- doc.go:533-534: the pull request "lets an implementation move (open, or merged other than into another issue's
branch)". -/
def LetsMove (pr : PullRequest) : Prop :=
  (pr.state = PullRequestOpen ∨ pr.state = PullRequestMerged) ∧ pr.mergedIntoIssueBase = false

instance (pr : PullRequest) : Decidable (LetsMove pr) := by unfold LetsMove; infer_instance

/-- LEGION's ruling of 2026-12-18 15:40Z, which doc.go:670-672 does not hold yet: a held completion is held only while
its pull request can still change, so at its own head a pull request merged into any branch applies it too. -/
def Applies (pr : PullRequest) : Prop := LetsMove pr ∨ pr.state = PullRequestMerged

instance (pr : PullRequest) : Decidable (Applies pr) := by unfold Applies; infer_instance

/-- INFRA-3570 spec v117, R13, with the owner's answer to D7: p carries new work at a new head, a new commit that is no
merge of main (`newWork`: a change of the task's work, a rebase, a force-push with new commits) at a head other than
PullRequest's. A merge of main and a change of base carry none. -/
def NewWork (s : State) (p : PullRequestEvent) : Prop := p.newWork = true ∧ p.pullRequest.head ≠ s.pullRequest.head

instance (s : State) (p : PullRequestEvent) : Decidable (NewWork s p) := by unfold NewWork; infer_instance

/-- p's pull request with the fields the core alone writes kept from PullRequest: its approval, why it last reset, the
merger's mark and the reviews it consumed (LEGION's Q5; R13 v117: the approval is the core's, no event carries it). -/
def kept (s : State) (p : PullRequestEvent) : PullRequest :=
  { p.pullRequest with approval := s.pullRequest.approval, resetWhy := s.pullRequest.resetWhy,
                       mergerTold := s.pullRequest.mergerTold, seenAt := s.pullRequest.seenAt,
                       seenId := s.pullRequest.seenId }

/-- Why the approval resets at new work (R13 v117, its first reset event). -/
def newWorkWhy : String := "a new commit that is no merge of main: a change of the task's work, a rebase or a force-push"

/-- doc.go:667-668, "PullRequest becomes p's, the write its handler made", restated for R13 v117 and D7: PullRequest
becomes p's with the fields the core alone writes kept (`kept`), and its approval reads no, with why, where it read yes
and p carries new work at a new head (`NewWork`). -/
def recorded (s : State) (p : PullRequestEvent) : State :=
  { s with pullRequest :=
      if s.pullRequest.approval.yes = true ∧ NewWork s p then
        { kept s p with approval := { yes := false }, resetWhy := newWorkWhy }
      else kept s p }

/-- The rule's PullRequest is the copy's `gatePull`. -/
theorem recorded_eq (s : State) (p : PullRequestEvent) :
    recorded s p = { s with pullRequest := gatePull s.pullRequest p } := by
  unfold recorded gatePull NewWork kept resetBy newWorkWhy
  by_cases hw : p.newWork = true <;> by_cases hh : p.pullRequest.head = s.pullRequest.head <;>
    by_cases hy : s.pullRequest.approval.yes = true <;> simp [hw, hh, hy]

/-- doc.go:670-671: "carrying row's report under the implement word"; a row's report is "that step's row's Version,
Role, Session, Commit as Head, Verdict, Summary and Report as Body" (doc.go:695-697). -/
def carried (row : Row) : Handoff :=
  { word := "implement", version := row.version, role := row.role, session := row.session, head := row.commit,
    verdict := row.verdict, summary := row.summary, body := row.report }

/-- doc.go:671, "telling Owner phase-finished": notice (phase-finished) tells Owner that T's step it left finished,
"its role, the phase T stood in, and row's Summary and Verdict" (doc.go:558-559), at T's Task and Place (doc.go:276). -/
def phaseFinished (s : State) (T : Task) (row : Row) : Notice :=
  { (default : Notice) with
    to := s.owner, kind := NoticePhaseFinished, task := T.id, place := T.«at», role := (stepAt T T.«at»).1.role,
    phase := Implementing, summary := row.summary, verdict := row.verdict }

/-- doc.go:671, "ending row's run": end_step names the run, "(Task, Place, Role, row's Claim, entry's Entry, row's
Record) with Result passed for a move on", and "Commit row's Commit" (doc.go:598-601); entry is the implementer's
run at rolePlace(T, implementer) with the highest Entry (doc.go:416-417). -/
def rowRun (s : State) (T : Task) (row : Row) : StepRecord :=
  { (default : StepRecord) with
    task := T.id, place := T.«at», role := (stepAt T T.«at»).1.role, claim := row.claim,
    entry := ((CaseRules.runThere s.runs T.id (CaseRules.rolePlaceOf T Implementer) Implementer).getD default).entry,
    result := ResultPassed,
    record := row.record, commit := row.commit }

/-- doc.go:670-672: "T moves on as a report's move does" (`moveOn`, To move on, doc.go:555-566) from the state where
PullRequest is p's and "MovedAt is t", carrying row's report, telling Owner phase-finished and ending row's run. -/
def moved (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat) (T : Task) (row : Row) :
    State × List Effect :=
  let st := moveOn { s := { recorded s p with movedAt := t }, effects := [], «at» := t } ti (carried row)
    (phaseFinished s T row) (rowRun s T row)
  (st.s, st.effects)

/-- doc.go:673, "notice (pull-request-missing) to Owner": a notice of Kind pull-request-missing to Owner, at T's Task
and Place, with the words of `words_held.go` for row's Commit and p's pull request; it takes the id LastEffect+1
(doc.go:17). -/
def missing (s : State) (T : Task) (row : Row) (pr : PullRequest) : Effect :=
  { (default : Effect) with
    id := s.lastEffect + 1, kind := EffectNotice
    notice := { (default : Notice) with
      to := s.owner, kind := NoticePullRequestMissing, task := T.id, place := T.«at»,
      why := pullRequestAtAnotherHeadWords s.issue row.commit pr s.implementer } }

/-- INFRA-3570 spec v117, R13 and A8: where T stands off implementing, the merger is told what PullRequest now reads,
from the state where PullRequest is p's (`recorded`), as the copy's `tellMerger` tells it: merge where the approval reads
yes and no stale step runs again, else hold, once for each head and status, where T stands at its merge. -/
def tellsMerger (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat) : State × List Effect :=
  let st := tellMerger { s := recorded s p, effects := [], «at» := t } ti
  (st.s, st.effects)


/-- LEGION's rulings of 2026-12-18 16:29Z and 17:48Z (INFRA-3570), which doc.go:667-674 does not hold yet: the pull
request `pr` can change no more and does not hold the commit `commit`: it is closed without merging (a reopen is a new
pull request), or merged, into any branch, at another head. -/
def SettledAt (pr : PullRequest) (commit : String) : Prop :=
  pr.state = PullRequestClosed ∨ pr.state = PullRequestMerged ∧ pr.head ≠ commit

instance (pr : PullRequest) (commit : String) : Decidable (SettledAt pr commit) := by
  unfold SettledAt; infer_instance

/-- LEGION's rulings of 2026-12-18 16:29Z and 17:48Z (INFRA-3570), which doc.go:667-674 does not hold yet: where
PullRequest is settled against row's Commit (`SettledAt`) and the tree does not linger, the event ends the hold as the
refusal the completion would have had at its own time (`settledPullRequestWords`: closed without merging, or naming
the merged head). From the state where PullRequest is p's, T, its wait cleared and its pass count raised, enters its
place again moved back, carrying no report, since the refusal is of the one row holds, with those words as the reason
of the start it owes (To enter a place, the copy's `enter`), and row's run ends failed, returned to T's place
(`endHold`). -/
def refused (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat) (T : Task) (row : Row) :
    State × List Effect :=
  let st := endHold { s := recorded s p, effects := [], «at» := t } ti
    (settledPullRequestWords T.id row.commit p.pullRequest) (rowRun s T row)
  (st.s, st.effects)

/-- LEGION's ruling of 2026-12-18 20:12Z (INFRA-3570): T's work is on main at the event `p`: T is on main (`onMain`:
its own pull request merged to main, or its passed head merged outside it), or p's pull request merged to main. -/
def WorkOnMain (T : Task) (p : PullRequestEvent) : Prop :=
  onMain T = true ∨ p.pullRequest.state = PullRequestMerged ∧ p.pullRequest.mergedIntoIssueBase = false

instance (T : Task) (p : PullRequestEvent) : Decidable (WorkOnMain T p) := by unfold WorkOnMain; infer_instance

/-- LEGION's ruling of 2026-12-18 20:12Z (INFRA-3570), which doc.go:667-674 does not hold yet: where the pull request
is settled against row's Commit, the tree does not linger and T's work is on main (`WorkOnMain`), the hold ends by
applying T's step as work on main (R7: no more work is asked of a merged task): from the state where PullRequest is
p's and MovedAt is t, T moves on as a report's move does, carrying row's report as the record holds it, under the
implement word (so the runner finds its row), telling Owner phase-finished and ending row's run, and its passed head is
the head on main (`mainHead`, `applyOnMain`). Row, and its Commit, stay: the held commit, on no merged head, which the
close's unmerged heads read. -/
def onMainApplied (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat) (T : Task) (row : Row) :
    State × List Effect :=
  let st := applyOnMain { s := recorded s p, effects := [], «at» := t } t ti
    (carried row) (phaseFinished s T row) (rowRun s T row)
    (mainHead T p.pullRequest)
  (st.s, st.effects)

/-- LEGION's rule of 2026-12-17 22:52Z (INFRA-3570), which doc.go:667-674 does not hold yet: no step changes a task
whose own pull request merged to main except to close it, so a task whose steps passed and whose own pull request
merged to main (`onMain`, a merge into another issue's branch is none) stands as on main, and its own
pull request's event moves nothing. -/
def StandsOnMain (T : Task) : Prop := onMain T = true ∧ stepsPassed T = true

instance (T : Task) : Decidable (StandsOnMain T) := by unfold StandsOnMain; infer_instance

/-- The whole output doc.go:667-674 gives a pull request event `p` at time `t` in the state `s`, with R13 v117's
PullRequest (`recorded`), A8's tell of the merger off implementing (`tellsMerger`), LEGION's case of a task that stands
as on main (`StandsOnMain`) and its rulings of 2026-12-18 15:40Z, 16:29Z, 17:48Z and 20:12Z on a pull request that can
change no more, in the copy's order. -/
def outcome (s : State) (t : Core.Time) (p : PullRequestEvent) : State × List Effect :=
  -- "changes nothing where p is not Own"
  if ¬ Own s p then (s, [])
  else match namedTask s p with
    -- no task p.Task names: "Anything else changes nothing more"
    | none => (recorded s p, [])
    | some ti =>
      let T := s.tasks.getD ti default
      let row := implementerRow s T
      -- R13 v117 and A8: off implementing the merger is told what PullRequest now reads
      if CaseRules.phaseOf T ≠ Implementing then tellsMerger s t p ti
      -- LEGION 2026-12-17 22:52Z: a task that stands as on main is not moved
      else if StandsOnMain T then (recorded s p, [])
      else if Judged T row then
        -- LEGION 2026-12-18 16:29Z and 17:48Z: a pull request closed, or merged at another head, ends the hold; 20:12Z:
        -- as work on main where T's work is on main. A task whose steps passed holds no completion to end, so its
        -- settled pull request changes nothing more (G1On10082's witness, 2026-12-19).
        if SettledAt p.pullRequest row.commit then
          if s.lingers = false ∧ stepsPassed T = false then
            if WorkOnMain T p then onMainApplied s t p ti T row else refused s t p ti T row
          else (recorded s p, [])
        else if row.commit = p.pullRequest.head then
          -- "where the tree does not linger and PullRequest lets an implementation move", or is merged (LEGION 15:40Z)
          if s.lingers = false ∧ Applies p.pullRequest then moved s t p ti T row
          else (recorded s p, [])
        -- "at another head, where p.Tells and PullRequest is open"
        else if p.tells = true ∧ p.pullRequest.state = PullRequestOpen then
          ({ recorded s p with lastEffect := s.lastEffect + 1 }, [missing s T row p.pullRequest])
        else (recorded s p, [])
      else (recorded s p, [])

end PullRequestRules

open PullRequestRules in
/-- doc.go:667-674 over a step function `stepFn`: at every state `s` and every pull request event `e` of the implementing
gate's own (`cause` ""), the output is the whole output the rule gives `e`'s pull request event at `e`'s time
(`PullRequestRules.outcome`). S3 widens the event to "a pull request of task T changed as the round reads it"
(`plan-one-decider-runner.md`, 1.4 row 3; LEGION's Q5, dispatch://INFRA-3570/comment/c09f8419-5c62-4204-981c-4a1ccdb21606):
an event with a cause is the round's (`roundEvent`, `pull_request_round_event`), whose guarantees `Round.lean` states. -/
def PullRequestEventRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventPullRequest → e.pullRequest.cause = "" →
    stepFn s e = outcome s e.«at» e.pullRequest

/-- The rule states the whole output: two step functions that meet it agree at every pull request event. -/
theorem rule_determines {f g : State → Event → State × List Effect} (hf : PullRequestEventRule f)
    (hg : PullRequestEventRule g) (s : State) (e : Event) (hk : e.kind = EventPullRequest)
    (hc : e.pullRequest.cause = "") : f s e = g s e :=
  (hf s e hk hc).trans (hg s e hk hc).symm

/-! ## The copy meets the rule -/

namespace PullRequestRules

theorem taskIndex_loop (id : String) : ∀ (l : List Task) (k : Nat),
    (Id.run (forIn l ((none : Option (Nat × Bool)), k) fun t (p : Option (Nat × Bool) × Nat) =>
      if (t.id == id) = true then pure (ForInStep.done (some (p.2, true), p.2))
      else pure (ForInStep.yield (none, p.2 + 1)))).1 =
      (l.findIdx? (fun t => t.id == id)).map (fun j => (k + j, true))
  | [], k => rfl
  | a :: l, k => by
    rw [List.forIn_cons]
    by_cases ha : (a.id == id) = true
    · simp [ha, List.findIdx?_cons]
    · have := taskIndex_loop id l (k + 1)
      simp only [ha, Bool.false_eq_true, ↓reduceIte] at this ⊢
      simp only [List.findIdx?_cons, ha, Bool.false_eq_true, ↓reduceIte, Option.map_map]
      refine this.trans ?_
      congr 1
      funext j
      simp only [Function.comp, Prod.mk.injEq, and_true]
      omega

/-- The copy's `taskIndex` finds the task `namedTask` names. -/
theorem taskIndex_eq (tasks : List Task) (id : String) :
    taskIndex tasks id = match tasks.findIdx? (·.id == id) with
      | some j => (j, true)
      | none => (0, false) := by
  have h := taskIndex_loop id tasks 0
  unfold taskIndex
  simp only [Id.run_bind] at h ⊢
  rw [h]
  cases tasks.findIdx? (fun t => t.id == id) <;> simp

theorem rowOf_loop (c : Row → Bool) : ∀ l : List Row,
    (forIn (m := Id) l ((none : Option (Row × Bool)), ()) fun w _ =>
      if c w = true then pure (ForInStep.done (some (w, true), ())) else pure (ForInStep.yield (none, ()))) =
      ((l.find? c).map (fun w => (w, true)), ())
  | [] => rfl
  | a :: l => by
    rw [List.forIn_cons]
    by_cases h : c a = true
    · simp [h]; rfl
    · simp only [h, Bool.false_eq_true, ↓reduceIte, pure_bind, List.find?_cons]
      exact rowOf_loop c l

/-- The copy's `rowAt`: the first row kept for the task, place and role, else a row of no completion. -/
theorem rowAt_eq (rows : List Row) (task : String) (place : Int64) (role : String) :
    rowAt rows task place role =
      match rows.find? (fun w => w.task == task && w.place == place && w.role == role) with
      | some w => w
      | none => { (default : Row) with task, place, role } := by
  unfold rowAt rowOf
  simp only [Id.run_bind]
  rw [rowOf_loop]
  cases rows.find? (fun w => w.task == task && w.place == place && w.role == role) <;> rfl

/-- `moveOn` ends a run whose result is unnamed as passed. -/
theorem moveOn_passed (st : Stepping) (ti : Nat) (c : Handoff) (e : Notice) (w : StepRecord) (hw : w.result = "") :
    moveOn st ti c e { w with result := ResultPassed } = moveOn st ti c e w := by
  unfold moveOn
  simp [hw, ResultPassed]

/-- `applyOnMain` ends a run whose result is unnamed as passed, as `moveOn` does. -/
theorem applyOnMain_passed (st : Stepping) (at' : Core.Time) (ti : Nat) (c : Handoff) (e : Notice) (w : StepRecord)
    (head : String) (hw : w.result = "") :
    applyOnMain st at' ti c e { w with result := ResultPassed } head = applyOnMain st at' ti c e w head := by
  unfold applyOnMain
  rw [moveOn_passed _ _ _ _ _ hw]

/-- `endHold` ends the held run failed whatever result it was handed. -/
theorem endHold_result (st : Stepping) (ti : Nat) (reason : String) (w : StepRecord) (x : String) :
    endHold st ti reason { w with result := x } = endHold st ti reason w := by
  unfold endHold
  rfl

theorem endingOf_implementing (s : State) (T : Task) (row : Row) (entry : Run) :
    endingOf s T Implementing row entry =
      (phaseFinished s T row,
        { (default : StepRecord) with
          task := T.id, place := T.«at», role := (stepAt T T.«at»).1.role, claim := row.claim, entry := entry.entry,
          record := row.record, commit := row.commit }) := by
  unfold endingOf phaseFinished
  simp [Implementing, Reviewing]

theorem letsMove_iff (pr : PullRequest) : LetsMove pr ↔ letsImplementationMove pr = true := by
  unfold LetsMove letsImplementationMove
  simp

theorem applies_iff (pr : PullRequest) : Applies pr ↔ appliesImplementation pr = true := by
  unfold Applies appliesImplementation
  rw [letsMove_iff]
  simp

/-- The copy's test of a pull request that ends a hold is `SettledAt`. -/
theorem settled_iff (pr : PullRequest) (commit : String) :
    (pr.state == PullRequestClosed || pr.state == PullRequestMerged && commit != pr.head) = true ↔
      SettledAt pr commit := by
  unfold SettledAt
  simp only [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq]
  constructor
  · rintro (h | ⟨h1, h2⟩)
    · exact Or.inl h
    · exact Or.inr ⟨h1, fun h => h2 h.symm⟩
  · rintro (h | ⟨h1, h2⟩)
    · exact Or.inl h
    · exact Or.inr ⟨h1, fun h => h2 h.symm⟩

theorem default_commit : (default : Row).commit = "" := rfl
theorem default_record : (default : Row).record = "" := rfl

/-- The copy's `pullRequestEvent` gives the rule's whole output. -/
theorem pullRequestEvent_eq (s : State) (t : Core.Time) (p : PullRequestEvent) :
    pullRequestEvent s t p = outcome s t p := by
  unfold pullRequestEvent outcome tellsMerger
  simp only [recorded_eq]
  by_cases hown : Own s p
  case neg =>
    have h' : ownPullRequest s p.pullRequest = false :=
      Bool.eq_false_iff.mpr fun h => hown ((own_iff s p).2 h)
    simp [hown, h']
  case pos =>
    have h' : ownPullRequest s p.pullRequest = true := (own_iff s p).1 hown
    simp only [hown, not_true_eq_false, ↓reduceIte]
    clear hown
    simp only [Id.run, h', Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    clear h'
    rw [taskIndex_eq]
    unfold namedTask
    cases hn : s.tasks.findIdx? (·.id == p.task) with
    | none => rfl
    | some ti =>
      simp only []
      generalize s.tasks.getD ti default = T
      simp only [CaseRules.standing_rule, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      by_cases hs : CaseRules.phaseOf T = Implementing
      case neg =>
        have hs' : (CaseRules.phaseOf T != Implementing) = true := by simpa using hs
        simp only [hs', hs, ne_eq, not_false_eq_true, ↓reduceIte]
        rfl
      simp only [hs, ne_eq, not_true_eq_false, ↓reduceIte]
      by_cases hM : StandsOnMain T
      · have hM' : (onMain T && stepsPassed T) = true := by
          simp only [Bool.and_eq_true]; exact hM
        simp only [hM', hM, ↓reduceIte]
        rfl
      have hM' : (onMain T && stepsPassed T) = false := by
        cases h1 : onMain T <;> cases h2 : stepsPassed T <;> simp_all [StandsOnMain]
      simp only [hM', hM, Bool.false_eq_true, ↓reduceIte]
      simp only [CaseRules.rolePlace_rule, CaseRules.entryRun_rule]
      rw [rowAt_eq]
      unfold implementerRow
      cases hr : s.rows.find?
          (fun w => w.task == T.id && w.place == CaseRules.rolePlaceOf T Implementer && w.role == Implementer) with
      | none =>
        have hj : ¬ Judged T default := by simp [Judged, default_commit, default_record]
        simp only [hj, ↓reduceIte, Option.getD_none]
        simp [default_commit, default_record]; rfl
      | some w =>
        have hp := List.find?_some hr
        simp only [Bool.and_eq_true, beq_iff_eq] at hp
        obtain ⟨⟨-, hplace⟩, -⟩ := hp
        simp only [Option.getD_some, endingOf_implementing, hplace]
        have hword : (handoffOf Implementing).1 = "implement" := by simp [handoffOf, Implementing, Planning]
        simp only [hword]
<<<<<<< HEAD
        by_cases hc : w.commit = "" ∧ w.record = ""
        · have hJ : ¬ Judged T w := fun h => h.2.elim (fun h' => h' hc.1) (fun h' => h' hc.2)
          simp [hc, hJ]; rfl
        · have hJ : Judged T w := ⟨hs, by
            by_cases h1 : w.commit = ""
            · exact Or.inr fun h2 => hc ⟨h1, h2⟩
            · exact Or.inl h1⟩
          have hc' : (w.commit == "" && w.record == "") = false := by
            by_cases h1 : w.commit = ""
            · have h2 : ¬ w.record = "" := fun h2 => hc ⟨h1, h2⟩
              simp [h2]
            · simp [h1]
          rw [ite_eq_left_of_eq_true _ _ (eq_true hJ)]
          simp only [hc', Bool.false_eq_true, ↓reduceIte]
          by_cases hh : w.commit = p.pullRequest.head
          · have hh' : (w.commit == p.pullRequest.head) = true := by simp [hh]
            rw [ite_eq_left_of_eq_true _ _ (eq_true hh)]
            simp only [hh', ↓reduceIte]
            by_cases hm : s.lingers = false ∧ LetsMove p.pullRequest
            · have hm' : (!s.lingers && letsImplementationMove p.pullRequest) = true := by
                rw [letsMove_iff] at hm; simp [hm.1, hm.2]
              rw [ite_eq_left_of_eq_true _ _ (eq_true hm)]
              simp only [hm', ↓reduceIte]
              unfold moved
              rw [recorded_eq, show rowRun s T w = { (endingOf s T Implementing w
                  ((CaseRules.runThere s.runs T.id (CaseRules.rolePlaceOf T Implementer) Implementer).getD
                    default)).2 with result := ResultPassed } from by
                rw [endingOf_implementing]; rfl, moveOn_passed _ _ _ _ _ (by rw [endingOf_implementing]; rfl),
                endingOf_implementing]
              rfl
            · have hm' : (!s.lingers && letsImplementationMove p.pullRequest) = false := by
                rw [letsMove_iff] at hm
                cases hl : s.lingers <;> cases hlm : letsImplementationMove p.pullRequest <;> simp_all
              rw [ite_eq_right_of_eq_false _ _ (eq_false hm)]
              simp only [hm', Bool.false_eq_true, ↓reduceIte]
              rfl
          · have hh' : (w.commit == p.pullRequest.head) = false := by simp [hh]
            rw [ite_eq_right_of_eq_false _ _ (eq_false hh)]
            simp only [hh', Bool.false_eq_true, ↓reduceIte]
            by_cases ht : p.tells = true ∧ p.pullRequest.state = PullRequestOpen
            · have ht' : (p.tells && p.pullRequest.state == PullRequestOpen) = true := by simp [ht.1, ht.2]
              rw [ite_eq_left_of_eq_true _ _ (eq_true ht)]
              simp only [ht', ↓reduceIte]
              rfl
            · have ht' : (p.tells && p.pullRequest.state == PullRequestOpen) = false := by
                cases h1 : p.tells <;> simp_all
              rw [ite_eq_right_of_eq_false _ _ (eq_false ht)]
              simp only [ht', Bool.false_eq_true, ↓reduceIte]
              rfl
||||||| merged common ancestors
        by_cases hs : CaseRules.phaseOf T = Implementing
        · by_cases hc : w.commit = "" ∧ w.record = ""
          · have hJ : ¬ Judged T w := fun h => h.2.elim (fun h' => h' hc.1) (fun h' => h' hc.2)
            simp [hs, hc, hJ]; rfl
          · have hJ : Judged T w := ⟨hs, by
              by_cases h1 : w.commit = ""
              · exact Or.inr fun h2 => hc ⟨h1, h2⟩
              · exact Or.inl h1⟩
            have hc' : (w.commit == "" && w.record == "") = false := by
              by_cases h1 : w.commit = ""
              · have h2 : ¬ w.record = "" := fun h2 => hc ⟨h1, h2⟩
                simp [h2]
              · simp [h1]
            rw [ite_eq_left_of_eq_true _ _ (eq_true hJ)]
            simp only [hs, hc', bne_self_eq_false, Bool.not_true, Bool.or_false, Bool.false_eq_true, ↓reduceIte]
            by_cases hh : w.commit = p.pullRequest.head
            · have hh' : (w.commit == p.pullRequest.head) = true := by simp [hh]
              rw [ite_eq_left_of_eq_true _ _ (eq_true hh)]
              simp only [hh', ↓reduceIte]
              by_cases hm : s.lingers = false ∧ LetsMove p.pullRequest
              · have hm' : (!s.lingers && letsImplementationMove p.pullRequest) = true := by
                  rw [letsMove_iff] at hm; simp [hm.1, hm.2]
                rw [ite_eq_left_of_eq_true _ _ (eq_true hm)]
                simp only [hm', ↓reduceIte]
                unfold moved
                rw [show rowRun s T w = { (endingOf s T Implementing w
                    ((CaseRules.runThere s.runs T.id (CaseRules.rolePlaceOf T Implementer) Implementer).getD
                      default)).2 with result := ResultPassed } from by
                  rw [endingOf_implementing]; rfl, moveOn_passed _ _ _ _ _ (by rw [endingOf_implementing]; rfl),
                  endingOf_implementing]
                rfl
              · have hm' : (!s.lingers && letsImplementationMove p.pullRequest) = false := by
                  rw [letsMove_iff] at hm
                  cases hl : s.lingers <;> cases hlm : letsImplementationMove p.pullRequest <;> simp_all
                rw [ite_eq_right_of_eq_false _ _ (eq_false hm)]
                simp only [hm', Bool.false_eq_true, ↓reduceIte]
                rfl
            · have hh' : (w.commit == p.pullRequest.head) = false := by simp [hh]
              rw [ite_eq_right_of_eq_false _ _ (eq_false hh)]
              simp only [hh', Bool.false_eq_true, ↓reduceIte]
              by_cases ht : p.tells = true ∧ p.pullRequest.state = PullRequestOpen
              · have ht' : (p.tells && p.pullRequest.state == PullRequestOpen) = true := by simp [ht.1, ht.2]
                rw [ite_eq_left_of_eq_true _ _ (eq_true ht)]
                simp only [ht', ↓reduceIte]
                rfl
              · have ht' : (p.tells && p.pullRequest.state == PullRequestOpen) = false := by
                  cases h1 : p.tells <;> simp_all
                rw [ite_eq_right_of_eq_false _ _ (eq_false ht)]
                simp only [ht', Bool.false_eq_true, ↓reduceIte]
                rfl
        · have hJ : ¬ Judged T w := fun h => hs h.1
          simp [hs, hJ]; rfl
=======
        by_cases hs : CaseRules.phaseOf T = Implementing
        · by_cases hc : w.commit = "" ∧ w.record = ""
          · have hJ : ¬ Judged T w := fun h => h.2.elim (fun h' => h' hc.1) (fun h' => h' hc.2)
            simp [hs, hc, hJ]; rfl
          · have hJ : Judged T w := ⟨hs, by
              by_cases h1 : w.commit = ""
              · exact Or.inr fun h2 => hc ⟨h1, h2⟩
              · exact Or.inl h1⟩
            have hc' : (w.commit == "" && w.record == "") = false := by
              by_cases h1 : w.commit = ""
              · have h2 : ¬ w.record = "" := fun h2 => hc ⟨h1, h2⟩
                simp [h2]
              · simp [h1]
            rw [ite_eq_left_of_eq_true _ _ (eq_true hJ)]
            simp only [hs, hc', bne_self_eq_false, Bool.not_true, Bool.or_false, Bool.false_eq_true, ↓reduceIte]
            by_cases hS : SettledAt p.pullRequest w.commit
            · have hS' := (settled_iff p.pullRequest w.commit).mpr hS
              rw [ite_eq_left_of_eq_true _ _ (eq_true hS)]
              simp only [hS', ↓reduceIte]
              by_cases hl : s.lingers = false ∧ stepsPassed T = false
              · have hl' : (!s.lingers && !stepsPassed T) = true := by
                  rw [hl.1, hl.2]; rfl
                rw [ite_eq_left_of_eq_true _ _ (eq_true hl)]
                simp only [hl', ↓reduceIte]
                by_cases hW : WorkOnMain T p
                · have hW' : (onMain T || mergedToMain p.pullRequest) = true := by
                    rcases hW with h | ⟨h1, h2⟩
                    · simp [h]
                    · simp [mergedToMain, h1, h2]
                  rw [ite_eq_left_of_eq_true _ _ (eq_true hW)]
                  simp only [hW', ↓reduceIte]
                  unfold onMainApplied
                  rw [show rowRun s T w = { (endingOf s T Implementing w
                      ((CaseRules.runThere s.runs T.id (CaseRules.rolePlaceOf T Implementer) Implementer).getD
                        default)).2 with result := ResultPassed } from by
                    rw [endingOf_implementing]; rfl,
                    applyOnMain_passed _ _ _ _ _ _ _ (by rw [endingOf_implementing]; rfl), endingOf_implementing]
                  rfl
                have hW' : (onMain T || mergedToMain p.pullRequest) = false := by
                  refine Bool.eq_false_iff.mpr fun h => hW ?_
                  simp only [Bool.or_eq_true] at h
                  rcases h with h | h
                  · exact Or.inl h
                  · unfold mergedToMain at h
                    simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] at h
                    exact Or.inr h
                rw [ite_eq_right_of_eq_false _ _ (eq_false hW)]
                simp only [hW', Bool.false_eq_true, ↓reduceIte]
                unfold refused
                rw [show rowRun s T w = { (endingOf s T Implementing w
                    ((CaseRules.runThere s.runs T.id (CaseRules.rolePlaceOf T Implementer) Implementer).getD
                      default)).2 with result := ResultPassed } from by
                  rw [endingOf_implementing]; rfl, endHold_result, endingOf_implementing]
                rfl
              · have hl' : (!s.lingers && !stepsPassed T) = false := by
                  cases h1 : s.lingers
                  · cases h2 : stepsPassed T
                    · exact absurd ⟨h1, h2⟩ hl
                    · rfl
                  · rfl
                rw [ite_eq_right_of_eq_false _ _ (eq_false hl)]
                simp only [hl', Bool.false_eq_true, ↓reduceIte]
                rfl
            have hS' : (p.pullRequest.state == PullRequestClosed ||
                p.pullRequest.state == PullRequestMerged && w.commit != p.pullRequest.head) = false :=
              Bool.eq_false_iff.mpr fun h => hS ((settled_iff p.pullRequest w.commit).mp h)
            rw [ite_eq_right_of_eq_false _ _ (eq_false hS)]
            simp only [hS', Bool.false_eq_true, ↓reduceIte]
            by_cases hh : w.commit = p.pullRequest.head
            · have hh' : (w.commit == p.pullRequest.head) = true := by simp [hh]
              rw [ite_eq_left_of_eq_true _ _ (eq_true hh)]
              simp only [hh', ↓reduceIte]
              by_cases hm : s.lingers = false ∧ Applies p.pullRequest
              · have hm' : (!s.lingers && appliesImplementation p.pullRequest) = true := by
                  rw [applies_iff] at hm; simp [hm.1, hm.2]
                rw [ite_eq_left_of_eq_true _ _ (eq_true hm)]
                simp only [hm', ↓reduceIte]
                unfold moved
                rw [show rowRun s T w = { (endingOf s T Implementing w
                    ((CaseRules.runThere s.runs T.id (CaseRules.rolePlaceOf T Implementer) Implementer).getD
                      default)).2 with result := ResultPassed } from by
                  rw [endingOf_implementing]; rfl, moveOn_passed _ _ _ _ _ (by rw [endingOf_implementing]; rfl),
                  endingOf_implementing]
                rfl
              · have hm' : (!s.lingers && appliesImplementation p.pullRequest) = false := by
                  rw [applies_iff] at hm
                  cases hl : s.lingers <;> cases hlm : appliesImplementation p.pullRequest <;> simp_all
                rw [ite_eq_right_of_eq_false _ _ (eq_false hm)]
                simp only [hm', Bool.false_eq_true, ↓reduceIte]
                rfl
            · have hh' : (w.commit == p.pullRequest.head) = false := by simp [hh]
              rw [ite_eq_right_of_eq_false _ _ (eq_false hh)]
              simp only [hh', Bool.false_eq_true, ↓reduceIte]
              by_cases ht : p.tells = true ∧ p.pullRequest.state = PullRequestOpen
              · have ht' : (p.tells && p.pullRequest.state == PullRequestOpen) = true := by simp [ht.1, ht.2]
                rw [ite_eq_left_of_eq_true _ _ (eq_true ht)]
                simp only [ht', ↓reduceIte]
                rfl
              · have ht' : (p.tells && p.pullRequest.state == PullRequestOpen) = false := by
                  cases h1 : p.tells <;> simp_all
                rw [ite_eq_right_of_eq_false _ _ (eq_false ht)]
                simp only [ht', Bool.false_eq_true, ↓reduceIte]
                rfl
        · have hJ : ¬ Judged T w := fun h => hs h.1
          simp [hs, hJ]; rfl
>>>>>>> 878283a50af5fc793522643ba590656f08b0221d

end PullRequestRules

/-- The copy's `step` meets doc.go:667-674. -/
theorem pull_request_event_rule : PullRequestEventRule step := by
  intro s e hk hc
  have h : step s e = pullRequestEvent s e.«at» e.pullRequest := by
    unfold step pullRequestStep
    simp [hk, hc, EventPullRequest, EventReport, EventDelivered]
  rw [h, PullRequestRules.pullRequestEvent_eq]

/-- S3: the copy's `step` at a widened pull request event (a `cause`) is the round's `roundEvent`. -/
theorem pull_request_round_event (s : State) (e : Event) (hk : e.kind = EventPullRequest)
    (hc : e.pullRequest.cause ≠ "") : step s e = roundEvent s e.«at» e.pullRequest := by
  unfold step pullRequestStep
  simp [hk, hc, EventPullRequest, EventReport, EventDelivered]

/-! ## Coverage: each case of the rule occurs on the copy -/

namespace PullRequestRules

/-! The fixtures of `Workflow.Witness` that the coverage reads (`Proofs.lean:7284-7314, 7317` at 57f5eba35f98), copied
as they are, since `Cores.Workflow.Proofs` does not build at that commit. -/
namespace Witness

def stepOf (phase role claim : String) (implements : Bool := false) : LineStep :=
  { (default : LineStep) with phase, role, claim, implements }

def line : List LineStep :=
  [stepOf Planning Planner "p", stepOf Implementing Implementer "i" true, stepOf Testing Tester "t",
   stepOf Reviewing Reviewer "v", stepOf Retro Implementer "i", stepOf Merging Merger "m"]

def run (place : Int64) (role claim : String) (entry : Int64) : Run :=
  { (default : Run) with task := "a", place, role, claim, entry, given := true }

def runs : List Run :=
  [run 1 Planner "p" 1, run 2 Implementer "i" 1, run 3 Tester "t" 1, run 4 Reviewer "v" 1,
   run 5 Implementer "i" 2, run 6 Merger "m" 1]

def task : Task := { (default : Task) with id := "a", line, state := TaskRunning }

/-- Task `a` running at `place`, each step before it and its own entered once; its pull request open at `h2`,
GitHub's merge state of it clean. -/
def at_ (place : Int64) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", mergeState := "clean" },
    tasks := [{ task with «at» := place }],
    runs := runs.take place.toNatClampNeg }

/-- The report of `role`'s claim at entry `entry`, its handoff record written where it writes one. -/
def by_ (role claim : String) (entry : Int64) (body : String) : Report :=
  { (default : Report) with
    key := role ++ "-" ++ toString entry, claim, role, task := "a", generation := 3, serving := 3, entry,
    commit := "h2", body, record := "rec",
    version := 1, session := "s" }

def implementer : Report := by_ Implementer "i" 1 "{}"

end Witness

open Witness

/-- The implementer's pass at `h9`, a head the pull request, open at `h2`, does not hold. -/
def heldPass : Report := { implementer with gitHubUnread := true, commit := "h9" }

/-- The state the held pass leaves: task `a` held in implementing (doc.go:533-536). -/
def held : State := (step (at_ 2) (NewReport 200 heldPass)).1

/-- A pull request event of the task `task`, at the head `head`, of held's pull request: Own, since it has the Repo and
Number of held's PullRequest. -/
def prEvent (task head : String) (tells : Bool) : Event :=
  NewPullRequest 300 { task, tells, pullRequest := { held.pullRequest with head } }

/-- The same event of another pull request: number 8, where held's PullRequest has number 0. -/
def otherEvent (task head : String) (tells : Bool) : Event :=
  NewPullRequest 300 { task, tells, pullRequest := { held.pullRequest with head, number := 8 } }

/-- Task `a` and the implementer's row of `held`. -/
def heldTask : Task := held.tasks.getD 0 default
def heldRow : Row := implementerRow held heldTask

/-- `held`'s pull request merged at `head`, into another issue's branch where `intoIssue`. -/
def mergedPr (head : String) (intoIssue : Bool) : PullRequest :=
  { held.pullRequest with state := PullRequestMerged, head := head, mergedIntoIssueBase := intoIssue }

/-- Task `a`'s own pull request event, of `mergedPr`. -/
def mergedEvent (head : String) (intoIssue : Bool) : Event :=
  NewPullRequest 300 { task := "a", own := true, tells := true, pullRequest := mergedPr head intoIssue }

/-- `held`'s pull request closed without merging at `head`. -/
def closedPr (head : String) : PullRequest := { held.pullRequest with state := PullRequestClosed, head := head }

/-- Task `a`'s own pull request event, of `closedPr`. -/
def closedEvent (head : String) : Event :=
  NewPullRequest 300 { task := "a", own := true, tells := true, pullRequest := closedPr head }

/-- The held pass: task `a` stays in implementing at place 2, its row holds the completion at `h9`, and Owner is
told that the pull request is missing. -/
theorem covers_held_pass :
    held.tasks.map (·.«at») = [2] ∧ heldRow.commit = "h9" ∧ held.pullRequest.head = "h2" ∧
    (step (at_ 2) (NewReport 200 heldPass)).2.any
      (fun f => f.kind == EffectNotice && f.notice.kind == NoticePullRequestMissing) = true := by
  decide +kernel

/-- Own, at row's Commit: T is judged, the tree does not linger and the pull request lets an implementation move,
so the held pass moves on: task `a` moves from implementing (2) to testing (3), the tester is owed with its open,
Owner is told phase-finished and the implementer's run ends. -/
theorem covers_held_pass_moves :
<<<<<<< HEAD
    Own held (prEvent "a" "h9" false).pullRequest ∧ namedTask held (prEvent "a" "h9" false).pullRequest = some 0 ∧
    Judged heldTask heldRow ∧ heldRow.commit = (prEvent "a" "h9" false).pullRequest.pullRequest.head ∧
    held.lingers = false ∧ LetsMove (prEvent "a" "h9" false).pullRequest.pullRequest ∧
    (step held (prEvent "a" "h9" false)).2.map (·.kind) =
||||||| merged common ancestors
    (prEvent "a" "h9" true false).pullRequest.own = true ∧ namedTask held (prEvent "a" "h9" true false).pullRequest = some 0 ∧
    Judged heldTask heldRow ∧ heldRow.commit = (prEvent "a" "h9" true false).pullRequest.pullRequest.head ∧
    held.lingers = false ∧ LetsMove (prEvent "a" "h9" true false).pullRequest.pullRequest ∧
    (step held (prEvent "a" "h9" true false)).2.map (·.kind) =
=======
    (prEvent "a" "h9" true false).pullRequest.own = true ∧ namedTask held (prEvent "a" "h9" true false).pullRequest = some 0 ∧
    Judged heldTask heldRow ∧ heldRow.commit = (prEvent "a" "h9" true false).pullRequest.pullRequest.head ∧
    held.lingers = false ∧ Applies (prEvent "a" "h9" true false).pullRequest.pullRequest ∧
    (step held (prEvent "a" "h9" true false)).2.map (·.kind) =
>>>>>>> 878283a50af5fc793522643ba590656f08b0221d
      [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    (step held (prEvent "a" "h9" false)).1.tasks.map (·.«at») = [3] ∧
    (step held (prEvent "a" "h9" false)).1.movedAt = 300 := by
  decide +kernel

/-- Not Own: the same event at the same head, of another pull request than task `a`'s own (another Number), changes
nothing. Restated for S1: the event carries no Own, so "not task `a`'s own" is a pull request that is not held's. -/
theorem covers_not_own :
    ¬ Own held (otherEvent "a" "h9" false).pullRequest ∧ step held (otherEvent "a" "h9" false) = (held, []) := by
  decide +kernel

/-- Own, at row's Commit, while the tree lingers: PullRequest becomes p's and nothing more changes. -/
theorem covers_lingers :
    step { held with lingers := true } (prEvent "a" "h9" false) =
      (recorded { held with lingers := true } (prEvent "a" "h9" false).pullRequest, []) ∧
    (recorded held (prEvent "a" "h9" false).pullRequest).pullRequest ≠ held.pullRequest := by
  decide +kernel

/-- Own, at another head, told, the pull request open: notice (pull-request-missing) to Owner, and task `a` stays. -/
theorem covers_missing :
    (prEvent "a" "h7" true).pullRequest.pullRequest.state = PullRequestOpen ∧
    step held (prEvent "a" "h7" true) =
      ({ recorded held (prEvent "a" "h7" true).pullRequest with lastEffect := held.lastEffect + 1 },
        [missing held heldTask heldRow (prEvent "a" "h7" true).pullRequest.pullRequest]) ∧
    (missing held heldTask heldRow (prEvent "a" "h7" true).pullRequest.pullRequest).notice.to = "L-1/architect" := by
  decide +kernel

/-- Own, at another head, not told: PullRequest becomes p's and nothing more changes. -/
theorem covers_untold :
    step held (prEvent "a" "h7" false) = (recorded held (prEvent "a" "h7" false).pullRequest, []) := by
  decide +kernel

/-- Own, of a task off implementing (in planning): the merger is told what PullRequest now reads (`tellsMerger`), and
task `a` stands at no merge, so nobody is told: PullRequest becomes p's and nothing more changes. -/
theorem covers_off_implementing :
    CaseRules.phaseOf ((at_ 1).tasks.getD 0 default) ≠ Implementing ∧
    step (at_ 1) (prEvent "a" "h9" true) = tellsMerger (at_ 1) 300 (prEvent "a" "h9" true).pullRequest 0 ∧
    step (at_ 1) (prEvent "a" "h9" true) = (recorded (at_ 1) (prEvent "a" "h9" true).pullRequest, []) := by
  decide +kernel

/-- Own, of a task in implementing whose implementer's row holds no completion (not judged): PullRequest becomes p's and
nothing more changes. Restated from S1's case on a task in planning, which is now the case off implementing. -/
theorem covers_unjudged :
    CaseRules.phaseOf ((at_ 2).tasks.getD 0 default) = Implementing ∧
    ¬ Judged ((at_ 2).tasks.getD 0 default) (implementerRow (at_ 2) ((at_ 2).tasks.getD 0 default)) ∧
    step (at_ 2) (prEvent "a" "h9" true) = (recorded (at_ 2) (prEvent "a" "h9" true).pullRequest, []) := by
  decide +kernel

/-- Task `a` at its merge (6), its own pull request's approval reading yes (R13 v117). -/
def atMergeYes : State := { at_ 6 with pullRequest := { (at_ 6).pullRequest with approval := { yes := true } } }

/-- Task `a`'s own pull request event at `head`, its pull request reading no approval, and its new commit no merge of
main where `work` is false (`newWork`). -/
def mergeEvent (head : String) (work : Bool) : Event :=
  NewPullRequest 300 { task := "a", tells := false, newWork := work, pullRequest := { (at_ 6).pullRequest with head } }

/-- Own, a merge of main at the merge, at the new head `h9`: no new work, so the approval reads yes as the state's read
(the event's reads no), and the merger is told to merge at `h9` (A8): its mark moves to the new head. -/
theorem covers_merge_of_main :
    ¬ NewWork atMergeYes (mergeEvent "h9" false).pullRequest ∧
    step atMergeYes (mergeEvent "h9" false) = tellsMerger atMergeYes 300 (mergeEvent "h9" false).pullRequest 0 ∧
    (step atMergeYes (mergeEvent "h9" false)).1.pullRequest.approval.yes = true ∧
    (step atMergeYes (mergeEvent "h9" false)).1.pullRequest.mergerTold = "merge@h9" ∧
    (step atMergeYes (mergeEvent "h9" false)).2.map (fun f => (f.kind, f.message.«to»)) =
      [(EffectRoleMessage, "m")] := by
  decide +kernel

/-- Own, new work at the new head `h9` at the merge: the approval reads no, with why (R13 v117, D7), and the merger is
told to hold at `h9` (A8). -/
theorem covers_new_work_resets :
    NewWork atMergeYes (mergeEvent "h9" true).pullRequest ∧
    (step atMergeYes (mergeEvent "h9" true)).1.pullRequest.approval.yes = false ∧
    (step atMergeYes (mergeEvent "h9" true)).1.pullRequest.resetWhy = newWorkWhy ∧
    (step atMergeYes (mergeEvent "h9" true)).1.pullRequest.mergerTold = "hold@h9" ∧
    (step atMergeYes (mergeEvent "h9" true)).2.map (fun f => (f.kind, f.message.«to»)) =
      [(EffectRoleMessage, "m")] := by
  decide +kernel

/-- Task `a`'s own pull request event at the completion's head `h9`, its pull request reading its approval yes. -/
def yesEvent : Event :=
  NewPullRequest 300 { task := "a", tells := false,
                       pullRequest := { held.pullRequest with head := "h9", approval := { yes := true } } }

/-- Own, at row's Commit, of a pull request that reads its approval yes: the approval is the core's, so PullRequest
keeps the state's, which reads no, while task `a` moves on to testing (3). -/
theorem covers_keeps_approval :
    held.pullRequest.approval.yes = false ∧ (step held yesEvent).1.pullRequest.approval.yes = false ∧
    (step held yesEvent).1.tasks.map (·.«at») = [3] := by
  decide +kernel

/-- Own, naming no task of the state: PullRequest becomes p's and nothing more changes. -/
theorem covers_no_task :
    namedTask held (prEvent "z" "h9" true).pullRequest = none ∧
    step held (prEvent "z" "h9" true) = (recorded held (prEvent "z" "h9" true).pullRequest, []) := by
  decide +kernel

/-- Own, at another head, the pull request merged into another issue's branch (LEGION 2026-12-18 16:29Z): the hold ends
as the completion's refusal. Task `a` stays at implementing (2), its pass count raised; the implementer is owed again
with the words that name the merged head `h7`, its start opened; the held run ends failed, returned to place 2; and the
row no longer holds the completion. Merged to main at `h7` (LEGION 20:12Z), the hold ends as work on main: `a` moves on
to place 3, its pass count kept, its passed head `h7`, the implementer's row still holding the completion at `h9`, and
no refusal. While the tree lingers, nothing more changes. -/
theorem covers_merged_other_head :
    step held (mergedEvent "h7" true) = refused held 300 (mergedEvent "h7" true).pullRequest 0 heldTask heldRow ∧
    (step held (mergedEvent "h7" true)).2.map (·.kind) = [EffectOweTask, EffectOpen, EffectEndStep] ∧
    ((step held (mergedEvent "h7" true)).2.getD 0 default).owe.reason =
      mergedAtAnotherHeadWords "a" "h9" (mergedEvent "h7" true).pullRequest.pullRequest ∧
    ((step held (mergedEvent "h7" true)).2.getD 0 default).owe.role = Implementer ∧
    ((step held (mergedEvent "h7" true)).2.getD 2 default).step.result = ResultFailed ∧
    ((step held (mergedEvent "h7" true)).2.getD 2 default).step.returnedTo = 2 ∧
    (step held (mergedEvent "h7" true)).1.tasks.map (fun u => (u.«at», u.pass)) = [(2, heldTask.pass + 1)] ∧
    (implementerRow (step held (mergedEvent "h7" true)).1 heldTask).commit = "" ∧
    step held (mergedEvent "h7" false) = onMainApplied held 300 (mergedEvent "h7" false).pullRequest 0 heldTask heldRow ∧
    (step held (mergedEvent "h7" false)).1.tasks.map (fun u => (u.«at», u.pass, u.passedHead)) =
      [(3, heldTask.pass, "h7")] ∧
    (implementerRow (step held (mergedEvent "h7" false)).1 heldTask).commit = "h9" ∧
    ((step held (mergedEvent "h7" false)).2.all fun f => f.kind != EffectRefuse) = true ∧
    (step { held with lingers := true } (mergedEvent "h7" false)) =
      (recorded { held with lingers := true } (mergedEvent "h7" false).pullRequest, []) := by
  decide +kernel

/-- Own, the pull request closed without merging (LEGION 2026-12-18 17:48Z): at another head, or at row's Commit, the
hold ends as the completion's refusal, closed without merging: the implementer is owed again with those words, its
start opened, and the held run ends; while the tree lingers, PullRequest becomes p's and nothing more changes. -/
theorem covers_closed_after_hold :
    step held (closedEvent "h7") = refused held 300 (closedEvent "h7").pullRequest 0 heldTask heldRow ∧
    (step held (closedEvent "h9")).2.map (·.kind) = [EffectOweTask, EffectOpen, EffectEndStep] ∧
    ((step held (closedEvent "h9")).2.getD 0 default).owe.reason = closedPullRequestWords "a" (closedPr "h9") ∧
    ((step held (closedEvent "h9")).2.getD 2 default).step.result = ResultFailed ∧
    step { held with lingers := true } (closedEvent "h9") =
      (recorded { held with lingers := true } (closedEvent "h9").pullRequest, []) := by
  decide +kernel

end PullRequestRules

/-- info: 'Workflow.pull_request_event_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pull_request_event_rule
/-- info: 'Workflow.rule_determines' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rule_determines
/-- info: 'Workflow.PullRequestRules.own_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.own_iff
/-- info: 'Workflow.PullRequestRules.taskIndex_loop' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.taskIndex_loop
/-- info: 'Workflow.PullRequestRules.taskIndex_eq' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.taskIndex_eq
/-- info: 'Workflow.PullRequestRules.rowOf_loop' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.rowOf_loop
/-- info: 'Workflow.PullRequestRules.rowAt_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.rowAt_eq
/-- info: 'Workflow.PullRequestRules.moveOn_passed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.moveOn_passed
/-- info: 'Workflow.PullRequestRules.endingOf_implementing' depends on axioms: [propext] -/
#guard_msgs in #print axioms PullRequestRules.endingOf_implementing
/-- info: 'Workflow.PullRequestRules.letsMove_iff' depends on axioms: [propext] -/
#guard_msgs in #print axioms PullRequestRules.letsMove_iff
/-- info: 'Workflow.PullRequestRules.default_commit' does not depend on any axioms -/
#guard_msgs in #print axioms PullRequestRules.default_commit
/-- info: 'Workflow.PullRequestRules.default_record' does not depend on any axioms -/
#guard_msgs in #print axioms PullRequestRules.default_record
/-- info: 'Workflow.PullRequestRules.recorded_eq' depends on axioms: [propext] -/
#guard_msgs in #print axioms PullRequestRules.recorded_eq
/-- info: 'Workflow.PullRequestRules.pullRequestEvent_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.pullRequestEvent_eq
/-- info: 'Workflow.PullRequestRules.covers_held_pass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_held_pass
/-- info: 'Workflow.PullRequestRules.covers_held_pass_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_held_pass_moves
/-- info: 'Workflow.PullRequestRules.covers_not_own' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_not_own
/-- info: 'Workflow.PullRequestRules.covers_lingers' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_lingers
/-- info: 'Workflow.PullRequestRules.covers_missing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_missing
/-- info: 'Workflow.PullRequestRules.covers_untold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_untold
/--
info: 'Workflow.PullRequestRules.covers_off_implementing' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms PullRequestRules.covers_off_implementing
/-- info: 'Workflow.PullRequestRules.covers_unjudged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_unjudged
/-- info: 'Workflow.PullRequestRules.covers_merge_of_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_merge_of_main
/--
info: 'Workflow.PullRequestRules.covers_new_work_resets' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms PullRequestRules.covers_new_work_resets
/--
info: 'Workflow.PullRequestRules.covers_keeps_approval' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms PullRequestRules.covers_keeps_approval
/-- info: 'Workflow.PullRequestRules.covers_no_task' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_no_task
/-- info: 'Workflow.PullRequestRules.endHold_result' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.endHold_result
/-- info: 'Workflow.PullRequestRules.covers_merged_other_head' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_merged_other_head
/-- info: 'Workflow.PullRequestRules.covers_closed_after_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_closed_after_hold
/-- info: 'Workflow.PullRequestRules.settled_iff' depends on axioms: [propext] -/
#guard_msgs in #print axioms PullRequestRules.settled_iff

end Workflow
