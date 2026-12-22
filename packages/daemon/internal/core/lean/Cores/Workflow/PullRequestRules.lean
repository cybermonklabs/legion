import Cores.Workflow.CaseRules
import Cores.Workflow.LoadedPlan

/-!
# The rule of a pull request event

doc.go:768-788:

> A PullRequest event p at time t changes nothing where p is not Own: p is Own where its pull request is the task's
> own, the one PullRequest holds (PullRequest is held, its State not empty, and p's pull request has its Repo and its
> Number). Otherwise PullRequest becomes p's, the row the record holds after its handler's write, and T, the task
> p.Task names, is judged where it stands in implementing, its steps not passed (a passed task holds no completion, on
> main or not, and its event moves nothing), and row, the row of the step T stands at (that step's role's row at T's
> place, as the settle reads it), holds a completion (a Commit or a Record): where PullRequest is closed without
> merging (a reopen is a new pull request), or merged (into any branch) at another head than row's Commit, and the
> tree does not linger, the event ends the hold: where T's work is on main (T on main, or PullRequest merged to main),
> T moves on as a report's move does, carrying row's report at the head on main, and its PassedHead is that head,
> PassedHeadOnMain kept only where that head was already its PassedHead (the loader computes the fact at the passed
> head), the held Commit staying in row and in the run's end for the close's unmerged heads (no more work is asked of a
> merged task); else T, its Wait cleared and its Pass+1, enters its place again moved back with no report, its start
> owed with the words of the refusal the completion would have had (closed without merging, or naming the merged
> head), and row's run ends failed, returned to T's place. Else at p's Head equal to row's Commit, T moves on as a
> report's move does, carrying row's report under the implement word, telling Owner phase-finished and ending row's
> run, where the tree does not linger and PullRequest lets an implementation move or is merged, and MovedAt is t; at
> another head, where p.Tells and PullRequest is open, notice (pull-request-missing) to Owner. While the tree lingers,
> nothing ends a hold. Anything else changes nothing more.

Before S1 the engine computed Own (`ownOfTask`, `workflow/pullrequest.go`) and the core trusted the flag. The event
carries the row the record holds (workflowcore's `Events.PullRequest`), and the loader reads PullRequest by the engine's
rule (the pull request of the task's applicable run, else the task's own row), so Own is identity: Repo and Number,
nothing else (`State.ownsPullRequest`, Go's `State.OwnsPullRequest`).

Row is the row of T's own step where it stands (`stepRow`, the row the settle of the attestations reads), and the run
every case ends is that step's run, never the implementer's row and run at rolePlace(T, implementer). Where T stands
at an implementer's step the two are one row. Where T stands at an implementing step of another role, the
implementer's row is another step's, or a row of no step, and no step moves on it (`Faults/PullRequestOwnRow.lean`
plants that read). `MovesOnOwnRow stepFn` states the rule as a guarantee: a pull request event moves a task only on a
completed row of the task's own current step, and `pull_request_moves_on_own_row` proves that the copy's `step` meets
it.

Main's replacement for legion #11578 (`held.go:31-38`), which doc.go:770 does not hold yet: T is judged where it
stands in implementing, or at a custom step (the phase step) whose line step implements (`Implements`: its plan step's
recorded type is implementation) and row's Verdict is pass. `implementationCompletion` (`Stepping.lean`, Go's
`step.go:609-618`) is that one decision, which the report and the refusal on a settled pull request read too, and
`Judged` reads it at phase(T). At such a custom step the move carries row's report under no word (a custom step's phase
ends with no handoff record, `handoffOf`), phase-finished names the phase step, and the notice at another head has the
step's words (`words_held.go:25-28`, `missingWords`); at an implementing step each is as doc.go says.
`covers_custom_step` shows each on the copy.

A task whose work is an existing pull request (`Task.pullRequestWork`, INFRA-3570) is read by one more case, before
the held implementation's, which never reads such a task (`workflow/held.go:15-30`, `workflow/review.go:386-408`):
GitHub's decision can arrive after the reviewer's report, so the task's own event decides a review reported at its
current head on the row of its own step (`ReportedReview`). The round settles with that row and its report, then the
attestations settle (`reviewSettled`); else PullRequest becomes p's and nothing more changes
(`existingReviewOutcome`). `MovesOnOwnRow` states this branch beside the ordinary one, and `covers_review_settled`
checks it on the fixture of `TestPullRequestWorkReviewDecisionAfterReport`, with the same states as ordinary work as
its control.

`PullRequestEventRule stepFn` states this rule over a step function, at every state and every pull request event,
with the whole output of each case, the state and every effect (`PullRequestRules.outcome`).
`pull_request_event_rule` proves that the copy's `step` meets it, and `rule_determines` proves that two step
functions that meet it agree at every pull request event. `PullRequestOwn` states the derived gate alone over every
state (`OwnOnly`) with the table of cases the Go note lists.

The rule uses terms that doc.go defines in other lines, read from doc.go in `CaseRules`: phase(T) is
`CaseRules.phaseOf` (doc.go:409-411), entry, the run of a role at a place with the highest Entry, is
`CaseRules.runThere` (doc.go:416-417); `CaseRules` proves each equal to the copy's `standing` and `entryRun`. The
phase-finished notice and the end of a run are as doc.go:558-559 and doc.go:596-601 name them, and "moves on as a
report's move does" is the copy's `moveOn` (To move on, doc.go:555-566). This module states from doc.go the task a pull
request event names, when T is judged, when a pull request lets an implementation move, and each effect the rule names.
-/

namespace Workflow

namespace PullRequestRules

/-- doc.go:667 as restated: p is Own where its pull request is the task's own, the one PullRequest holds: PullRequest
is held (its State is not empty), and p's pull request has its Repo and its Number. -/
def Own (s : State) (p : PullRequestEvent) : Prop :=
  s.pullRequest.state ≠ "" ∧ p.pullRequest.repo = s.pullRequest.repo ∧ p.pullRequest.number = s.pullRequest.number

instance (s : State) (p : PullRequestEvent) : Decidable (Own s p) := by unfold Own; infer_instance

/-- The copy's `State.ownsPullRequest` is `Own`. -/
theorem own_iff (s : State) (p : PullRequestEvent) : Own s p ↔ s.ownsPullRequest p.pullRequest = true := by
  unfold Own State.ownsPullRequest
  simp [Bool.and_eq_true, bne_iff_ne, beq_iff_eq, and_assoc]

/-- doc.go:668, "T, the task p.Task names": the index in `s.tasks` of the first task with the id `p.task`. -/
def namedTask (s : State) (p : PullRequestEvent) : Option Nat := s.tasks.findIdx? (·.id == p.task)

/-- doc.go:771-774: T "is judged where it stands in implementing" (phase(T), doc.go:409-411), "its steps not passed (a
passed task holds no completion, on main or not, and its event moves nothing)", and row "holds a completion (a Commit or
a Record)". A task's steps passed where it is passed, verifying or done (`stepsPassed`), whatever role its last step
has. Main's replacement for legion #11578 (`held.go:31-38`): where T stands, phase(T), takes row's Verdict as an
implementation's completion (`implementationCompletion`): T stands in implementing, or at a custom step that implements
and row's Verdict is pass. -/
def Judged (T : Task) (row : Row) : Prop :=
  implementationCompletion T (CaseRules.phaseOf T) row.verdict = true ∧ stepsPassed T = false ∧
    (row.commit ≠ "" ∨ row.record ≠ "")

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

/-- doc.go:667-668: "PullRequest becomes p's, the write its handler made". -/
def recorded (s : State) (p : PullRequestEvent) : State := { s with pullRequest := p.pullRequest }

/-- doc.go:670-671: "carrying row's report under the implement word"; a row's report is "that step's row's Version,
Role, Session, Commit as Head, Verdict, Summary and Report as Body" (doc.go:695-697), with the row's Record.
At a custom step the word is none (`handoffOf`, `step.go:586-600`). -/
def carried (T : Task) (row : Row) : Handoff :=
  { word := if CaseRules.phaseOf T = Implementing then "implement" else "", version := row.version, role := row.role,
    session := row.session, head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report,
    record := row.record }

/-- doc.go:671, "telling Owner phase-finished": notice (phase-finished) tells Owner that T's step it left finished,
"its role, the phase T stood in, and row's Summary and Verdict" (doc.go:558-559), at T's Task and Place (doc.go:276).
The phase T stood in is phase(T): implementing, or the phase step at a custom step (`held.go:49` and `63`). -/
def phaseFinished (s : State) (T : Task) (row : Row) : Notice :=
  { (default : Notice) with
    to := s.owner, kind := NoticePhaseFinished, task := T.id, place := T.«at», role := (stepAt T T.«at»).1.role,
    phase := CaseRules.phaseOf T, summary := row.summary, verdict := row.verdict }

/-- doc.go:671, "ending row's run": end_step names the run, "(Task, Place, Role, row's Claim, entry's Entry, row's
Record) with Result passed for a move on", and "Commit row's Commit" (doc.go:598-601); entry is the run of T's step's
role at T's place with the highest Entry (doc.go:416-417), the run of row. -/
def rowRun (s : State) (T : Task) (row : Row) : StepRecord :=
  { (default : StepRecord) with
    task := T.id, place := T.«at», role := (stepAt T T.«at»).1.role, claim := row.claim,
    entry := ((CaseRules.runThere s.runs T.id T.«at» (stepAt T T.«at»).1.role).getD default).entry,
    result := ResultPassed,
    record := row.record, commit := row.commit }

/-- doc.go:670-672: "T moves on as a report's move does" (`moveOn`, To move on, doc.go:555-566) from the state where
PullRequest is p's and "MovedAt is t", carrying row's report, telling Owner phase-finished and ending row's run. -/
def moved (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat) (T : Task) (row : Row) :
    State × List Effect :=
  let st := moveOn { s := { recorded s p with movedAt := t }, effects := [], «at» := t } ti (carried T row)
    (phaseFinished s T row) (rowRun s T row)
  (st.s, st.effects)

/-- A webhook notice asks the owner to check the live head; it does not offer a carry (`workflow/held.go:73-74`). -/
def missingWords (s : State) (T : Task) (row : Row) (pr : PullRequest) : String :=
  let builtIn := CaseRules.phaseOf T == Implementing
  let worker := if builtIn && s.implementer != "" then s.implementer else CaseRules.stepClaim s T T.«at»
  pullRequestAtAnotherHeadWords s.issue T.id row pr (if worker == "" then row.claim else worker) builtIn false

/-- doc.go:673, "notice (pull-request-missing) to Owner": a notice of Kind pull-request-missing to Owner, at T's Task
and Place, with the words of `words_held.go` for row and p's pull request (`missingWords`); it takes the id
LastEffect+1 (doc.go:17). -/
def missing (s : State) (T : Task) (row : Row) (pr : PullRequest) : Effect :=
  { (default : Effect) with
    id := s.lastEffect + 1, kind := EffectNotice
    notice := { (default : Notice) with
      to := s.owner, kind := NoticePullRequestMissing, task := T.id, place := T.«at»,
      why := missingWords s T row pr } }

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
implement word at an implementing step (so the runner finds its row) and under no word at a custom step (`carried`),
telling Owner phase-finished and ending row's run, and its passed head is the head on main (`mainHead`, `applyOnMain`).
Row, and its Commit, stay: the held commit, on no merged head, which the close's unmerged heads read. -/
def onMainApplied (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat) (T : Task) (row : Row) :
    State × List Effect :=
  let st := applyOnMain { s := recorded s p, effects := [], «at» := t } t ti
    (carried T row) (phaseFinished s T row) (rowRun s T row)
    (mainHead T p.pullRequest)
  (st.s, st.effects)

/-- `workflow/review.go:388-400` (INFRA-3570): an existing pull request's review is reported and its round decides it.
The tree does not linger and is in the workflow, T stands at reviewing and waits for nothing, and row, the row of T's
own step, completed at a named Commit that is T's PassedHead, the pull request's head its work stands at; the round
`r` approves or rejects. -/
def ReportedReview (s : State) (T : Task) (row : Row) (r : Round) : Prop :=
  s.lingers = false ∧ s.outOfWorkflow = false ∧ standing T = Reviewing ∧ T.wait = "" ∧
    row.completed ≠ 0 ∧ row.commit ≠ "" ∧ row.commit = T.passedHead ∧
    (r.outcome = .roundApproved ∨ r.outcome = .roundRejected)

instance (s : State) (T : Task) (row : Row) (r : Round) : Decidable (ReportedReview s T row r) := by
  unfold ReportedReview; infer_instance

/-- The review round of T on the row of its own step at the event `p` at time `t`: the copy's `reviewRound`
(doc.go:708-713) where PullRequest is p's. -/
def eventRound (s : State) (t : Core.Time) (p : PullRequestEvent) (T : Task) : Round :=
  reviewRound (recorded s p) T (stepRow s T) t

/-- `workflow/review.go:401-407`: the round `r` settles T's review from `st`. The round's answer to the reviewer's
completion (`applyRound`, `r` the round both before and now) acts on row: it carries row's report under its phase's
word (`handoffOfRow`), tells Owner phase-finished and ends row's run (`endingOf` at reviewing, of the run of row's role
at T's place with the highest Entry, `entryRun`). Where T left its place, MovedAt is the stepping's time. Then the
attestations settle (`settleAttestations`). -/
def reviewSettles (st : Stepping) (ti : Nat) (T : Task) (row : Row) (r : Round) : Stepping := Id.run do
  let (entry, _) := entryRun st.s.runs T.id T.«at» row.role
  let (ended, worked) := endingOf st.s T Reviewing row entry
  let mut next := applyRound st ti row r r (handoffOfRow Reviewing row) ended worked
  if (next.s.tasks.getD ti default).«at» != T.«at» then
    next := { next with s.movedAt := next.«at» }
  return settleAttestations next

/-- T's reported review settled, from the state where PullRequest is p's at the event's time `t`, on the row of T's own
step, as the event's whole output: the state and every effect. -/
def reviewSettled (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat) (T : Task) : State × List Effect :=
  let st := reviewSettles { s := recorded s p, effects := [], «at» := t } ti T (stepRow s T) (eventRound s t p T)
  (st.s, st.effects)

/-- Go's `pullRequestEvent` for a task whose work is an existing pull request (`Task.pullRequestWork`,
`workflow/held.go:15-30`, INFRA-3570): GitHub's decision can arrive after the reviewer's report, so the event decides
a reported review (`ReportedReview`, `reviewSettled`); anything else records the pull request and changes nothing
more. -/
def existingReviewOutcome (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat) : State × List Effect :=
  if ReportedReview s (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))
      (eventRound s t p (s.tasks.getD ti default)) then
    reviewSettled s t p ti (s.tasks.getD ti default)
  else (recorded s p, [])

/-- The whole output doc.go:768-788 gives a pull request event `p` at time `t` in the state `s`: row, the row of T's own
step (`stepRow`), and its cases of a pull request that can change no more. A task whose steps passed is not judged
(`Judged`), so its event records the pull request and changes nothing more. A task whose work is an existing pull
request is read by `existingReviewOutcome` alone (INFRA-3570); every case after it is the ordinary task's. -/
def outcome (s : State) (t : Core.Time) (p : PullRequestEvent) : State × List Effect :=
  -- "changes nothing where p is not Own"
  if ¬ Own s p then (s, [])
  else match namedTask s p with
    -- no task p.Task names: "Anything else changes nothing more"
    | none => (recorded s p, [])
    | some ti =>
      let T := s.tasks.getD ti default
      let row := stepRow s T
      -- INFRA-3570: an existing pull request's event can decide its reported review.
      if T.pullRequestWork then existingReviewOutcome s t p ti
      else if Judged T row then
        -- LEGION 2026-12-18 16:29Z and 17:48Z: a pull request closed, or merged at another head, ends the hold; 20:12Z:
        -- as work on main where T's work is on main.
        if SettledAt p.pullRequest row.commit then
          if s.lingers = false then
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
/-- doc.go:667-674 over a step function `stepFn`: at every state `s` and every pull request event `e`, the output is
the whole output the rule gives `e`'s pull request event at `e`'s time (`PullRequestRules.outcome`). -/
def PullRequestEventRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventPullRequest → stepFn s e = outcome s e.«at» e.pullRequest

/-- The rule states the whole output: two step functions that meet it agree at every pull request event. -/
theorem rule_determines {f g : State → Event → State × List Effect} (hf : PullRequestEventRule f)
    (hg : PullRequestEventRule g) (s : State) (e : Event) (hk : e.kind = EventPullRequest) : f s e = g s e :=
  (hf s e hk).trans (hg s e hk).symm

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

/-- `endingOf` at a step that is not a review: the phase-finished notice of `stands`, and the end of the run at row's
Commit. -/
theorem endingOf_held {stands : Phase} (h : (stands == Reviewing) = false) (s : State) (T : Task) (row : Row)
    (entry : Run) :
    endingOf s T stands row entry =
      ({ (default : Notice) with
          to := s.owner, kind := NoticePhaseFinished, task := T.id, place := T.«at»,
          role := (stepAt T T.«at»).1.role, phase := stands, summary := row.summary, verdict := row.verdict },
        { (default : StepRecord) with
          task := T.id, place := T.«at», role := (stepAt T T.«at»).1.role, claim := row.claim, entry := entry.entry,
          record := row.record, commit := row.commit }) := by
  unfold endingOf
  simp [h]

/-- An implementation's completion is taken only where the task stands in implementing or at a custom step. -/
theorem stands_of_completion {T : Task} {stands : Phase} {verdict : String}
    (h : implementationCompletion T stands verdict = true) : stands = Implementing ∨ stands = StepPhase := by
  cases h1 : stands == Implementing
  · cases h2 : stands == StepPhase
    · unfold implementationCompletion at h
      simp [h1, h2] at h
    · exact Or.inr (beq_iff_eq.mp h2)
  · exact Or.inl (beq_iff_eq.mp h1)

/-- A judged task stands in implementing or at a custom step. -/
theorem judged_stands {T : Task} {row : Row} (h : Judged T row) :
    CaseRules.phaseOf T = Implementing ∨ CaseRules.phaseOf T = StepPhase :=
  stands_of_completion h.1

/-- Where T stands in implementing or at a custom step, the copy's `handoffOf` gives the word `carried` names. -/
theorem handoffOf_held {T : Task} (hs : CaseRules.phaseOf T = Implementing ∨ CaseRules.phaseOf T = StepPhase) :
    handoffOf (CaseRules.phaseOf T) =
      (if CaseRules.phaseOf T = Implementing then "implement" else "",
        if CaseRules.phaseOf T = Implementing then Implementer else "") := by
  rcases hs with h | h <;> rw [h] <;>
    first | decide | simp [handoffOf, Implementing, StepPhase, Planning, Testing, Reviewing]

/-- The copy's words of notice (pull-request-missing) are `missingWords`. -/
theorem heldHeadWords_eq (s : State) (T : Task) (row : Row) (pr : PullRequest) :
    heldHeadWords s T row pr = missingWords s T row pr := by
  unfold heldHeadWords missingWords
  rw [CaseRules.standing_rule, CaseRules.claimOf_rule]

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

/-- The copy's `settleReportedPullRequestReview` from `st`, with its three tests as it writes them.
`settleReported_copy` shows it is the copy's; `reportedSteps_eq` reads it as `ReportedReview` and `reviewSettles`. -/
def reportedSteps (st : Stepping) (ti : Nat) (T : Task) (row : Row) (r : Round) : Stepping :=
  if st.s.lingers || st.s.outOfWorkflow || standing T != Reviewing || T.wait != "" then st
  else if row.completed == 0 || row.commit == "" || row.commit != T.passedHead then st
  else if r.outcome != .roundApproved && r.outcome != .roundRejected then st
  else reviewSettles st ti T row r

theorem settleReported_copy (st : Stepping) (ti : Nat) :
    settleReportedPullRequestReview st ti =
      reportedSteps st ti (st.s.tasks.getD ti default) (stepRow st.s (st.s.tasks.getD ti default))
        (reviewRound st.s (st.s.tasks.getD ti default) (stepRow st.s (st.s.tasks.getD ti default)) st.«at») :=
  rfl

/-- The copy's three tests are `ReportedReview`. -/
theorem reportedSteps_eq (st : Stepping) (ti : Nat) (T : Task) (row : Row) (r : Round) :
    reportedSteps st ti T row r = if ReportedReview st.s T row r then reviewSettles st ti T row r else st := by
  unfold reportedSteps
  by_cases c1 : (st.s.lingers || st.s.outOfWorkflow || standing T != Reviewing || T.wait != "") = true
  · have hR : ¬ ReportedReview st.s T row r := by
      rintro ⟨hl, ho, hp, hw, -⟩
      simp [hl, ho, hp, hw] at c1
    rw [if_pos c1, if_neg hR]
  rw [if_neg c1]
  by_cases c2 : (row.completed == 0 || row.commit == "" || row.commit != T.passedHead) = true
  · have hR : ¬ ReportedReview st.s T row r := by
      rintro ⟨-, -, -, -, hc, hn, hh, -⟩
      simp only [Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq] at c2
      rcases c2 with (h | h) | h
      · exact hc h
      · exact hn h
      · exact h hh
    rw [if_pos c2, if_neg hR]
  rw [if_neg c2]
  by_cases c3 : (r.outcome != .roundApproved && r.outcome != .roundRejected) = true
  · have hR : ¬ ReportedReview st.s T row r := by
      rintro ⟨-, -, -, -, -, -, -, hd⟩
      simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at c3
      rcases hd with h | h
      · exact c3.1 h
      · exact c3.2 h
    rw [if_pos c3, if_neg hR]
  have hR : ReportedReview st.s T row r := by
    refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
    · cases h : st.s.lingers
      · rfl
      · exact absurd (by simp [h]) c1
    · cases h : st.s.outOfWorkflow
      · rfl
      · exact absurd (by simp [h]) c1
    · exact Classical.byContradiction fun h => c1 (by simp [h])
    · exact Classical.byContradiction fun h => c1 (by simp [h])
    · exact fun h => c2 (by simp [h])
    · exact fun h => c2 (by simp [h])
    · exact Classical.byContradiction fun h => c2 (by simp [h])
    · refine Classical.byContradiction fun h => c3 ?_
      rw [not_or] at h
      simp [h.1, h.2]
  rw [if_neg c3, if_pos hR]

/-- The copy's answer to the own event of a task whose work is an existing pull request, from the state where
PullRequest is p's, is `existingReviewOutcome`. -/
theorem prEvent_eq (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat) :
    ((settleReportedPullRequestReview { s := recorded s p, effects := [], «at» := t } ti).s,
      (settleReportedPullRequestReview { s := recorded s p, effects := [], «at» := t } ti).effects) =
      existingReviewOutcome s t p ti := by
  have h := (settleReported_copy { s := recorded s p, effects := [], «at» := t } ti).trans
    (reportedSteps_eq _ ti _ _ _)
  unfold existingReviewOutcome reviewSettled
  by_cases hR : ReportedReview s (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))
      (eventRound s t p (s.tasks.getD ti default))
  · rw [if_pos hR]
    exact congrArg (fun x : Stepping => (x.s, x.effects)) (h.trans (if_pos hR))
  · rw [if_neg hR]
    exact congrArg (fun x : Stepping => (x.s, x.effects)) (h.trans (if_neg hR))

/-- The copy's `pullRequestEvent` gives the rule's whole output. -/
theorem pullRequestEvent_eq (s : State) (t : Core.Time) (p : PullRequestEvent) :
    pullRequestEvent s t p = outcome s t p := by
  unfold pullRequestEvent outcome
  by_cases hown : Own s p
  case neg =>
    have h' : s.ownsPullRequest p.pullRequest = false :=
      Bool.eq_false_iff.mpr fun h => hown ((own_iff s p).2 h)
    simp [hown, h']
  case pos =>
    have h' : s.ownsPullRequest p.pullRequest = true := (own_iff s p).1 hown
    simp only [hown, not_true_eq_false, ↓reduceIte]
    clear hown
    simp only [Id.run, h', Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    clear h'
    rw [taskIndex_eq]
    unfold namedTask
    cases hn : s.tasks.findIdx? (·.id == p.task) with
    | none => rfl
    | some ti =>
      simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      -- INFRA-3570: an existing pull request's own event is read by `existingReviewOutcome`.
      by_cases hW : (s.tasks.getD ti default).pullRequestWork = true
      · simp only [hW, eq_self_iff_true, ↓reduceIte]
        exact prEvent_eq s t p ti
      have hW' : (s.tasks.getD ti default).pullRequestWork = false := Bool.eq_false_iff.mpr hW
      simp only [hW', Bool.false_eq_true, ↓reduceIte]
      generalize s.tasks.getD ti default = T
      by_cases hP : stepsPassed T = true
      · have hJ : ∀ row, ¬ Judged T row := fun _ h => by rw [h.2.1] at hP; exact absurd hP (by decide)
        simp only [hP, eq_self_iff_true, ↓reduceIte, hJ]
        rfl
      have hP' : stepsPassed T = false := by simpa using hP
      simp only [hP', Bool.or_false, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      simp only [CaseRules.standing_rule, CaseRules.entryRun_rule]
      generalize stepRow s T = w
      by_cases hs : CaseRules.phaseOf T = Implementing ∨ CaseRules.phaseOf T = StepPhase
      case neg =>
        -- T stands where no completion is an implementation's: the copy returns before it reads the row.
        have hs' : (CaseRules.phaseOf T != Implementing && CaseRules.phaseOf T != StepPhase) = true := by
          simp only [Bool.and_eq_true, bne_iff_ne, ne_eq]
          exact ⟨fun h => hs (Or.inl h), fun h => hs (Or.inr h)⟩
        have hJ : ¬ Judged T w := fun h => hs (stands_of_completion h.1)
        simp only [hs', hJ, ↓reduceIte]
        rfl
      case pos =>
        have hs' : (CaseRules.phaseOf T != Implementing && CaseRules.phaseOf T != StepPhase) = false := by
          rcases hs with h | h <;> simp [h]
        have hR : (CaseRules.phaseOf T == Reviewing) = false := by
          rcases hs with h | h <;> rw [h] <;> first | decide | simp [Implementing, StepPhase, Reviewing]
        simp only [hs', Bool.false_eq_true, ↓reduceIte, endingOf_held hR, handoffOf_held hs]
        by_cases hJ : Judged T w
        case neg =>
          have hc : (!implementationCompletion T (CaseRules.phaseOf T) w.verdict ||
              (w.commit == "" && w.record == "")) = true := by
            cases hi : implementationCompletion T (CaseRules.phaseOf T) w.verdict
            · rfl
            · have h1 : w.commit = "" := Classical.byContradiction fun h1 => hJ ⟨hi, hP', Or.inl h1⟩
              have h2 : w.record = "" := Classical.byContradiction fun h2 => hJ ⟨hi, hP', Or.inr h2⟩
              simp [h1, h2]
          simp only [hc, hJ, ↓reduceIte]
          rfl
        case pos =>
          have hc : (!implementationCompletion T (CaseRules.phaseOf T) w.verdict ||
              (w.commit == "" && w.record == "")) = false := by
            rw [hJ.1]
            rcases hJ.2.2 with h | h <;> simp [h]
          rw [ite_eq_left_of_eq_true _ _ (eq_true hJ)]
          simp only [hc, Bool.false_eq_true, ↓reduceIte]
          by_cases hS : SettledAt p.pullRequest w.commit
          · have hS' := (settled_iff p.pullRequest w.commit).mpr hS
            rw [ite_eq_left_of_eq_true _ _ (eq_true hS)]
            simp only [hS', ↓reduceIte]
            by_cases hl : s.lingers = false
            · have hl' : (!s.lingers) = true := by rw [hl]; rfl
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
                rw [show rowRun s T w = { (endingOf s T (CaseRules.phaseOf T) w
                    ((CaseRules.runThere s.runs T.id T.«at» (stepAt T T.«at»).1.role).getD
                      default)).2 with result := ResultPassed } from by
                  rw [endingOf_held hR]; rfl,
                  applyOnMain_passed _ _ _ _ _ _ _ (by rw [endingOf_held hR]; rfl), endingOf_held hR]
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
              rw [show rowRun s T w = { (endingOf s T (CaseRules.phaseOf T) w
                  ((CaseRules.runThere s.runs T.id T.«at» (stepAt T T.«at»).1.role).getD
                    default)).2 with result := ResultPassed } from by
                rw [endingOf_held hR]; rfl, endHold_result, endingOf_held hR]
              rfl
            · have hl' : (!s.lingers) = false := by
                cases h1 : s.lingers
                · exact absurd h1 hl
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
              rw [show rowRun s T w = { (endingOf s T (CaseRules.phaseOf T) w
                  ((CaseRules.runThere s.runs T.id T.«at» (stepAt T T.«at»).1.role).getD
                    default)).2 with result := ResultPassed } from by
                rw [endingOf_held hR]; rfl, moveOn_passed _ _ _ _ _ (by rw [endingOf_held hR]; rfl),
                endingOf_held hR]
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
              unfold tellPullRequestAtAnotherHead
              rw [heldHeadWords_eq] <;> rfl
            · have ht' : (p.tells && p.pullRequest.state == PullRequestOpen) = false := by
                cases h1 : p.tells <;> simp_all
              rw [ite_eq_right_of_eq_false _ _ (eq_false ht)]
              simp only [ht', Bool.false_eq_true, ↓reduceIte]
              rfl

/-- A step's row that holds a completion is a kept row: where none is kept, `stepRow` answers the zero row, which holds
none. -/
theorem stepRow_kept (s : State) (T : Task) (h : (stepRow s T).commit ≠ "" ∨ (stepRow s T).record ≠ "") :
    stepRow s T ∈ s.rows := by
  unfold stepRow at h ⊢
  rw [rowAt_eq] at h ⊢
  revert h
  cases hr : s.rows.find? (fun w => w.task == T.id && w.place == T.«at» && w.role == (stepAt T T.«at»).1.role) with
  | none => intro h; exact absurd h (fun h' => h'.elim (fun c => c rfl) (fun c => c rfl))
  | some w => intro _; exact List.mem_of_find?_eq_some hr

/-- An implementing step that `stepAt` answers is a step of the line. -/
theorem mem_of_stepAt_implementing {X : Task} {p : Int64} (hp : (stepAt X p).1.phase = Implementing) :
    (stepAt X p).1 ∈ X.line := by
  unfold stepAt at hp ⊢
  split at hp
  · exact absurd hp (by decide)
  · rename_i hc
    simp only [hc, Bool.false_eq_true, ↓reduceIte]
    rw [List.getD_eq_getElem?_getD] at hp ⊢
    rcases hx : X.line[(p - 1).toNatClampNeg]? with _ | y
    · rw [hx] at hp; exact absurd hp (by decide)
    · rw [Option.getD_some]; exact List.mem_of_getElem? hx

/-- Where `t` stands at a step of `role`, rolePlace(t, role) is its own place. -/
theorem rolePlace_self {t : Task} {role : String} (hs : (stepAt t t.«at»).2 = true)
    (hr : (stepAt t t.«at»).1.role = role) : rolePlace t role = t.«at» := by
  rw [CaseRules.rolePlace_rule]
  unfold CaseRules.rolePlaceOf
  simp only [CaseRules.stepAt_rule] at hs hr
  cases hx : CaseRules.stepOf t t.«at» with
  | none => simp [hx] at hs
  | some x =>
    simp only [hx, Option.getD_some] at hr
    simp [hr]

/-- Where every implementing step of every task is the implementer's (`Progress.ImplementerSteps`, the loader's contract
on lines), the row of a task's own step at an implementing step is the implementer's row at
rolePlace(T, implementer). -/
theorem stepRow_implementer {s : State} {T : Task} (hS : Progress.ImplementerSteps s) (hT : T ∈ s.tasks)
    (hs : (stepAt T T.«at»).2 = true) (hp : (stepAt T T.«at»).1.phase = Implementing) :
    stepRow s T = rowAt s.rows T.id (rolePlace T Implementer) Implementer := by
  have hr : (stepAt T T.«at»).1.role = Implementer := hS T hT _ (mem_of_stepAt_implementing hp) hp
  unfold stepRow
  rw [rolePlace_self hs hr, hr]

end PullRequestRules

/-- The copy's `step` meets doc.go:667-674. -/
theorem pull_request_event_rule : PullRequestEventRule step := by
  intro s e hk
  have h : step s e = pullRequestEvent s e.«at» e.pullRequest := by
    unfold step
    simp [hk, EventPullRequest, EventReport, EventDelivered]
  rw [h, PullRequestRules.pullRequestEvent_eq]

open PullRequestRules in
/-- A pull request event moves a task only on a completed row of the task's own current step, over a step function
`stepFn`. At every state `s` and every pull request event `e`, an output whose tasks differ from `s`'s acts on T, the
task `e` names, on `stepRow s T`, the row of T's step where it stands. Where T's work is not an existing pull request: T
is judged (that row holds an implementation completion, a Commit or a Record, and T's steps did not pass), that row
completed (Completed above 0) under the loader's contract `Progress.CompletionsCompleted` (a fact of the state, since a
judged row is a kept one, `stepRow_kept`), and the output is one of the rule's moves on that row: at the pull request's
head equal to the row's Commit, T's move (`moved`); where the pull request is settled against that Commit
(`SettledAt`), the hold's end as work on main (`onMainApplied`) or as the completion's refusal (`refused`). Where T's
work is an existing pull request (INFRA-3570): T's review is reported on that row, completed, and the event's round
decides it (`ReportedReview`), and the output is that review settled (`reviewSettled`). -/
def MovesOnOwnRow (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventPullRequest → (stepFn s e).1.tasks ≠ s.tasks →
    ∃ ti, namedTask s e.pullRequest = some ti ∧
      ((s.tasks.getD ti default).pullRequestWork = false ∧
        Judged (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default)) ∧
        (Progress.CompletionsCompleted s → (stepRow s (s.tasks.getD ti default)).completed ≠ 0) ∧
        ((stepRow s (s.tasks.getD ti default)).commit = e.pullRequest.pullRequest.head ∧
            stepFn s e = moved s e.«at» e.pullRequest ti (s.tasks.getD ti default)
              (stepRow s (s.tasks.getD ti default)) ∨
          SettledAt e.pullRequest.pullRequest (stepRow s (s.tasks.getD ti default)).commit ∧
            (stepFn s e = onMainApplied s e.«at» e.pullRequest ti (s.tasks.getD ti default)
                (stepRow s (s.tasks.getD ti default)) ∨
              stepFn s e = refused s e.«at» e.pullRequest ti (s.tasks.getD ti default)
                (stepRow s (s.tasks.getD ti default)))) ∨
      (s.tasks.getD ti default).pullRequestWork = true ∧
        ReportedReview s (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))
          (eventRound s e.«at» e.pullRequest (s.tasks.getD ti default)) ∧
        stepFn s e = reviewSettled s e.«at» e.pullRequest ti (s.tasks.getD ti default))

open PullRequestRules in
/-- The copy's `step` meets LEGION's rule: a pull request event moves a task only on a completed row of the task's own
current step, and an existing pull request's event only on its reported review. -/
theorem pull_request_moves_on_own_row : MovesOnOwnRow step := by
  intro s e hk
  rw [pull_request_event_rule s e hk]
  generalize e.«at» = t
  generalize e.pullRequest = p
  unfold outcome
  by_cases ho : ¬ Own s p
  · rw [ite_eq_left ho]; intro hm; exact (hm rfl).elim
  rw [ite_eq_right ho]
  cases hn : namedTask s p with
  | none => intro hm; exact (hm rfl).elim
  | some ti =>
    refine fun hm => ⟨ti, rfl, ?_⟩
    revert hm
    dsimp only
    -- INFRA-3570: an existing pull request moves only on its reported review.
    by_cases hW : (s.tasks.getD ti default).pullRequestWork = true
    · rw [if_pos hW]
      unfold existingReviewOutcome
      by_cases hR : ReportedReview s (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))
          (eventRound s t p (s.tasks.getD ti default))
      · rw [if_pos hR]
        exact fun _ => Or.inr ⟨hW, hR, rfl⟩
      · rw [if_neg hR]
        intro hm; exact (hm rfl).elim
    rw [if_neg hW]
    intro hm
    refine Or.inl ⟨Bool.eq_false_iff.mpr hW, ?_⟩
    revert hm
    generalize s.tasks.getD ti default = T
    by_cases hJ : Judged T (stepRow s T)
    · rw [ite_eq_left hJ]
      have hC : Progress.CompletionsCompleted s → (stepRow s T).completed ≠ 0 :=
        fun hc => hc _ (stepRow_kept s T hJ.2.2) hJ.2.2
      by_cases hS : SettledAt p.pullRequest (stepRow s T).commit
      · rw [ite_eq_left hS]
        by_cases hl : s.lingers = false
        · rw [ite_eq_left hl]
          intro _
          refine ⟨hJ, hC, Or.inr ⟨hS, ?_⟩⟩
          by_cases hW : WorkOnMain T p
          · rw [ite_eq_left hW]; exact Or.inl rfl
          · rw [ite_eq_right hW]; exact Or.inr rfl
        · rw [ite_eq_right hl]; intro hm; exact (hm rfl).elim
      · rw [ite_eq_right hS]
        by_cases hh : (stepRow s T).commit = p.pullRequest.head
        · rw [ite_eq_left hh]
          by_cases hl : s.lingers = false ∧ Applies p.pullRequest
          · rw [ite_eq_left hl]; exact fun _ => ⟨hJ, hC, Or.inl ⟨hh, rfl⟩⟩
          · rw [ite_eq_right hl]; intro hm; exact (hm rfl).elim
        · rw [ite_eq_right hh]
          split <;> (intro hm; exact (hm rfl).elim)
    · rw [ite_eq_right hJ]; intro hm; exact (hm rfl).elim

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

/-- Task `a` and the row of its own step, the implementer's at place 2, of `held`. -/
def heldTask : Task := held.tasks.getD 0 default
def heldRow : Row := stepRow held heldTask

/-- `held`'s pull request merged at `head`, into another issue's branch where `intoIssue`. -/
def mergedPr (head : String) (intoIssue : Bool) : PullRequest :=
  { held.pullRequest with state := PullRequestMerged, head := head, mergedIntoIssueBase := intoIssue }

/-- Task `a`'s own pull request event, of `mergedPr`: Own, since it has the Repo and Number of held's PullRequest. -/
def mergedEvent (head : String) (intoIssue : Bool) : Event :=
  NewPullRequest 300 { task := "a", tells := true, pullRequest := mergedPr head intoIssue }

/-- `held`'s pull request closed without merging at `head`. -/
def closedPr (head : String) : PullRequest := { held.pullRequest with state := PullRequestClosed, head := head }

/-- Task `a`'s own pull request event, of `closedPr`: Own, since it has the Repo and Number of held's PullRequest. -/
def closedEvent (head : String) : Event :=
  NewPullRequest 300 { task := "a", tells := true, pullRequest := closedPr head }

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
    Own held (prEvent "a" "h9" false).pullRequest ∧ namedTask held (prEvent "a" "h9" false).pullRequest = some 0 ∧
    Judged heldTask heldRow ∧ heldRow.commit = (prEvent "a" "h9" false).pullRequest.pullRequest.head ∧
    held.lingers = false ∧ Applies (prEvent "a" "h9" false).pullRequest.pullRequest ∧
    (step held (prEvent "a" "h9" false)).2.map (·.kind) =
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

/-- Own, of a task in planning (not judged): PullRequest becomes p's and nothing more changes. -/
theorem covers_unjudged :
    ¬ Judged ((at_ 1).tasks.getD 0 default) (stepRow (at_ 1) ((at_ 1).tasks.getD 0 default)) ∧
    step (at_ 1) (prEvent "a" "h9" true) = (recorded (at_ 1) (prEvent "a" "h9" true).pullRequest, []) := by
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
to place 3, its pass count kept, its passed head `h7`, its step's row still holding the completion at `h9`, and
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
    (stepRow (step held (mergedEvent "h7" true)).1 heldTask).commit = "" ∧
    step held (mergedEvent "h7" false) = onMainApplied held 300 (mergedEvent "h7" false).pullRequest 0 heldTask heldRow ∧
    (step held (mergedEvent "h7" false)).1.tasks.map (fun u => (u.«at», u.pass, u.passedHead)) =
      [(3, heldTask.pass, "h7")] ∧
    (stepRow (step held (mergedEvent "h7" false)).1 heldTask).commit = "h9" ∧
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

/-- Task `a`'s line with a custom step at place 2 (the phase step) of the role `builder`, of the implementation type
where `implements`. -/
def customLine (implements : Bool) : List LineStep :=
  [Witness.stepOf Planning Planner "p", Witness.stepOf StepPhase "builder" "b" implements,
   Witness.stepOf Testing Tester "t"]

/-- Task `a` running at its custom step (place 2), each step to it entered once; the step's row holds a completion at
`h9` with the Verdict `verdict`; its pull request is open at `h2`. -/
def customAt (implements : Bool) (verdict : String) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2", mergeState := "clean" },
    tasks := [{ Witness.task with line := customLine implements, «at» := 2 }],
    runs := [Witness.run 1 Planner "p" 1, Witness.run 2 "builder" "b" 1],
    rows := [{ (default : Row) with
      task := "a", place := 2, role := "builder", claim := "b", commit := "h9", record := "rec", verdict }] }

/-- Task `a` and the row of its custom step, of `customAt`. -/
def customTask (implements : Bool) (verdict : String) : Task := (customAt implements verdict).tasks.getD 0 default
def customRow (implements : Bool) (verdict : String) : Row :=
  stepRow (customAt implements verdict) (customTask implements verdict)

/-- Task `a`'s own pull request event at `head`, told where `tells`: Own, since it has the Repo and Number of
`customAt`'s PullRequest. -/
def customEvent (implements : Bool) (verdict head : String) (tells : Bool) : Event :=
  NewPullRequest 300 { task := "a", tells, pullRequest := { (customAt implements verdict).pullRequest with head } }

/-- Main's replacement for legion #11578 (`held.go:31-38`), at a custom step that implements, its row's Verdict pass:
T is judged, so the pull request at row's Commit moves `a` on from its custom step (2) to testing (3) as a report's
move does (`moved`), carrying row's report under no word. At another head, told, the pull request open, Owner is told
with the step's words (`missingWords`), not the implementer's. The same row failed, or the same step not of the
implementation type, is not judged: the pull request is recorded and nothing more changes. -/
theorem covers_custom_step :
    Judged (customTask true VerdictPass) (customRow true VerdictPass) ∧
    step (customAt true VerdictPass) (customEvent true VerdictPass "h9" false) =
      moved (customAt true VerdictPass) 300 (customEvent true VerdictPass "h9" false).pullRequest 0
        (customTask true VerdictPass) (customRow true VerdictPass) ∧
    (step (customAt true VerdictPass) (customEvent true VerdictPass "h9" false)).1.tasks.map (·.«at») = [3] ∧
    (carried (customTask true VerdictPass) (customRow true VerdictPass)).word = "" ∧
    step (customAt true VerdictPass) (customEvent true VerdictPass "h7" true) =
      ({ recorded (customAt true VerdictPass) (customEvent true VerdictPass "h7" true).pullRequest with
          lastEffect := (customAt true VerdictPass).lastEffect + 1 },
        [missing (customAt true VerdictPass) (customTask true VerdictPass) (customRow true VerdictPass)
          (customEvent true VerdictPass "h7" true).pullRequest.pullRequest]) ∧
    missingWords (customAt true VerdictPass) (customTask true VerdictPass) (customRow true VerdictPass)
        (customEvent true VerdictPass "h7" true).pullRequest.pullRequest ≠
      pullRequestAtAnotherHeadWords "L-7" "a" (customRow true VerdictPass)
        (customEvent true VerdictPass "h7" true).pullRequest.pullRequest (customAt true VerdictPass).implementer true false ∧
    ¬ Judged (customTask true VerdictFail) (customRow true VerdictFail) ∧
    step (customAt true VerdictFail) (customEvent true VerdictFail "h9" false) =
      (recorded (customAt true VerdictFail) (customEvent true VerdictFail "h9" false).pullRequest, []) ∧
    ¬ Judged (customTask false VerdictPass) (customRow false VerdictPass) ∧
    step (customAt false VerdictPass) (customEvent false VerdictPass "h9" false) =
      (recorded (customAt false VerdictPass) (customEvent false VerdictPass "h9" false).pullRequest, []) := by
  decide +kernel

/-! ### An existing pull request's reported review (INFRA-3570)

The fixture of `TestPullRequestWorkReviewDecisionAfterReport` (`workflow/pull_request_work_table_test.go:66-88`): task
`m`'s work is its own pull request, `o/r#12`, open at `m1`; its line is a review that attests, the owner's acceptance
and its merge. The reviewer reports at `m1` before GitHub's decision, so the review waits; the decision then reaches the
row, and the pull request's event decides the review. -/

namespace ReviewWork

def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", attests := true, type := TypeReview }

def acceptStep : LineStep := { (default : LineStep) with phase := Accepting, role := Architect, owner := true }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

/-- Task `m`'s own pull request, `o/r#12`, open at `m1`, GitHub's merge state of it clean. -/
def ownPull : PullRequest :=
  { (default : PullRequest) with
    state := PullRequestOpen, head := "m1", repo := "o/r", number := 12, task := "m", mergeState := MergeStateClean }

/-- GitHub's decision `state` at `m1`. -/
def decisionOf (state : String) : ReviewDecision :=
  { (default : ReviewDecision) with state, head := "m1", body := "review body" }

/-- Task `m` at its review (place 1), passed at `m1`, its work its own pull request. -/
def task : Task :=
  { (default : Task) with
    id := "m", pullRequestWork := true, «at» := 1, state := TaskRunning, passedHead := "m1",
    pullState := PullRequestOpen, pullHead := "m1", pullRepo := "o/r", pullNumber := 12,
    line := [reviewStep, acceptStep, mergeStep] }

/-- The reviewer's run of place 1, entry 1. -/
def run : Run :=
  { (default : Run) with task := "m", place := 1, role := Reviewer, claim := "v", entry := 1, given := true }

/-- The reviewer's row of place 1, with no decision yet. -/
def row : Row := { (default : Row) with task := "m", place := 1, role := Reviewer, decision := decisionOf "" }

def start : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    pullRequest := ownPull, tasks := [task], runs := [run], rows := [row] }

/-- The reviewer's report at `m1`, its handoff record `rec-rev`. -/
def report : Report :=
  { (default : Report) with
    key := "review", claim := "v", role := Reviewer, task := "m", generation := 3, serving := 3, entry := 1,
    commit := "m1", summary := "review", body := "{\"review\":1}", record := "rec-rev", version := 1,
    session := "s-rev" }

/-- The state the report leaves. -/
def reported : State := (step start (NewReport 200 report)).1

/-- That state with GitHub's decision `state` at `m1` on its first row, the reviewer's. -/
def decided (state : String) : State :=
  { reported with rows := reported.rows.set 0 { reported.rows.getD 0 default with decision := decisionOf state } }

/-- Task `m`'s own pull request's event, as the record holds the pull request after the report. -/
def event : Event := NewPullRequest 201 { task := "m", pullRequest := reported.pullRequest, tells := false }

/-- The ordinary control: the same state with `m`'s work not its pull request. -/
def ordinary (state : String) : State :=
  { (decided state) with tasks := (decided state).tasks.map fun u => { u with pullRequestWork := false } }

/-- The event on `s` takes the existing pull request's case: `m`'s review is reported and the event's round decides
it; `m` moves to the owner's acceptance (place 2) with `m`'s own `verdict` at `m1` as its one evidence, and no join is
asked. -/
def Settles (s : State) (verdict : String) : Prop :=
  ReportedReview s (s.tasks.getD 0 default) (stepRow s (s.tasks.getD 0 default))
      (eventRound s 201 event.pullRequest (s.tasks.getD 0 default)) ∧
    (step s event).1.tasks.map (·.«at») = [2] ∧
    (step s event).1.evidence.map (fun a => (a.task, a.attester, a.verdict, a.sourceHead)) =
      [("m", "m", verdict, "m1")] ∧
    ((step s event).2.all fun f => f.kind != EffectJoin) = true

instance (s : State) (verdict : String) : Decidable (Settles s verdict) := by unfold Settles; infer_instance

end ReviewWork

/-- The reviewer's report at `m1`, before GitHub's decision, leaves task `m` at its review. Once the decision is on the
row, the pull request's event settles the review: approval and rejection each move `m` to the owner's acceptance, with
its own pass or fail at `m1` (`ReviewWork.Settles`). The ordinary control, the same states with `m`'s work not its pull
request, records the pull request and moves nothing. -/
theorem covers_review_settled :
    ReviewWork.reported.tasks.map (·.«at») = [1] ∧
    ReviewWork.Settles (ReviewWork.decided DecisionApproved) VerdictPass ∧
    ReviewWork.Settles (ReviewWork.decided DecisionChangesRequested) VerdictFail ∧
    step (ReviewWork.ordinary DecisionApproved) ReviewWork.event =
      (recorded (ReviewWork.ordinary DecisionApproved) ReviewWork.event.pullRequest, []) ∧
    step (ReviewWork.ordinary DecisionChangesRequested) ReviewWork.event =
      (recorded (ReviewWork.ordinary DecisionChangesRequested) ReviewWork.event.pullRequest, []) := by
  decide +kernel

end PullRequestRules

/-- info: 'Workflow.PullRequestRules.covers_review_settled' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_review_settled
/-- info: 'Workflow.PullRequestRules.settleReported_copy' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.settleReported_copy
/-- info: 'Workflow.PullRequestRules.reportedSteps_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.reportedSteps_eq
/-- info: 'Workflow.PullRequestRules.prEvent_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.prEvent_eq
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
/-- info: 'Workflow.PullRequestRules.endingOf_held' depends on axioms: [propext] -/
#guard_msgs in #print axioms PullRequestRules.endingOf_held
/-- info: 'Workflow.PullRequestRules.heldHeadWords_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.heldHeadWords_eq
/-- info: 'Workflow.PullRequestRules.letsMove_iff' depends on axioms: [propext] -/
#guard_msgs in #print axioms PullRequestRules.letsMove_iff
/-- info: 'Workflow.PullRequestRules.default_commit' does not depend on any axioms -/
#guard_msgs in #print axioms PullRequestRules.default_commit
/-- info: 'Workflow.PullRequestRules.default_record' does not depend on any axioms -/
#guard_msgs in #print axioms PullRequestRules.default_record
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
/-- info: 'Workflow.PullRequestRules.covers_unjudged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_unjudged
/-- info: 'Workflow.PullRequestRules.covers_no_task' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_no_task
/-- info: 'Workflow.PullRequestRules.endHold_result' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.endHold_result
/-- info: 'Workflow.PullRequestRules.covers_merged_other_head' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_merged_other_head
/-- info: 'Workflow.PullRequestRules.covers_closed_after_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_closed_after_hold
/-- info: 'Workflow.PullRequestRules.covers_custom_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_custom_step
/-- info: 'Workflow.PullRequestRules.settled_iff' depends on axioms: [propext] -/
#guard_msgs in #print axioms PullRequestRules.settled_iff
/-- info: 'Workflow.PullRequestRules.stepRow_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.stepRow_kept
/-- info: 'Workflow.PullRequestRules.mem_of_stepAt_implementing' depends on axioms: [propext] -/
#guard_msgs in #print axioms PullRequestRules.mem_of_stepAt_implementing
/-- info: 'Workflow.PullRequestRules.rolePlace_self' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.rolePlace_self
/-- info: 'Workflow.PullRequestRules.stepRow_implementer' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.stepRow_implementer
/-- info: 'Workflow.pull_request_moves_on_own_row' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pull_request_moves_on_own_row

end Workflow
