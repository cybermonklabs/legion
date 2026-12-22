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
has. -/
def Judged (T : Task) (row : Row) : Prop :=
  CaseRules.phaseOf T = Implementing ∧ stepsPassed T = false ∧ (row.commit ≠ "" ∨ row.record ≠ "")

instance (T : Task) (row : Row) : Decidable (Judged T row) := by unfold Judged; infer_instance

/-- The implementer's row remains observable even when another role holds the standing step. -/
def implementerRow (s : State) (t : Task) : Row :=
  (s.rows.find? fun w => w.task == t.id && w.place == CaseRules.rolePlaceOf t Implementer &&
    w.role == Implementer).getD default

/-- doc.go:533-534: the pull request "lets an implementation move (open, or merged other than into another issue's
branch)". -/
def LetsMove (pr : PullRequest) : Prop :=
  (pr.state = PullRequestOpen ∨ pr.state = PullRequestMerged) ∧ pr.mergedIntoIssueBase = false

instance (pr : PullRequest) : Decidable (LetsMove pr) := by unfold LetsMove; infer_instance

/-- LEGION's ruling of 2026-12-18 15:40Z, which doc.go:670-672 does not hold yet: a held completion is held only while
its pull request can still change, so at its own head a pull request merged into any branch applies it too. -/
def Applies (pr : PullRequest) : Prop := LetsMove pr ∨ pr.state = PullRequestMerged

instance (pr : PullRequest) : Decidable (Applies pr) := by unfold Applies; infer_instance

/-- New work at a different head clears approval unless the event returns to the exact approved head. -/
def NewWork (s : State) (p : PullRequestEvent) : Prop :=
  p.newWork = true ∧ p.pullRequest.head ≠ s.pullRequest.head ∧
    ¬ (s.pullRequest.approval.yes = true ∧ s.pullRequest.approval.head ≠ "" ∧
       p.pullRequest.head = s.pullRequest.approval.head)

instance (s : State) (p : PullRequestEvent) : Decidable (NewWork s p) := by unfold NewWork; infer_instance

/-- An observation keeps the fields that only the workflow writes. -/
def kept (s : State) (p : PullRequestEvent) : PullRequest :=
  { p.pullRequest with approval := s.pullRequest.approval, resetWhy := s.pullRequest.resetWhy,
                       mergerTold := s.pullRequest.mergerTold, seenAt := s.pullRequest.seenAt,
                       seenId := s.pullRequest.seenId }

def newWorkWhy : String := "the head changed without a forward merge of main"

def recorded (s : State) (p : PullRequestEvent) : State :=
  { s with pullRequest :=
      if s.pullRequest.approval.yes = true ∧ NewWork s p then
        { kept s p with approval := { yes := false, head := "" }, resetWhy := newWorkWhy }
      else kept s p }

theorem recorded_eq (s : State) (p : PullRequestEvent) :
    recorded s p = { s with pullRequest := gatePull s.pullRequest p } := by
  unfold recorded gatePull NewWork kept resetBy newWorkWhy
  by_cases hw : p.newWork = true <;> by_cases hh : p.pullRequest.head = s.pullRequest.head <;>
    by_cases hy : s.pullRequest.approval.yes = true <;> by_cases ha : s.pullRequest.approval.head = "" <;>
    by_cases hr : p.pullRequest.head = s.pullRequest.approval.head <;>
    simp [hw, hh, hy, ha, hr] <;> split <;> rfl

/-- Off implementing, the gate checks the saved approval before it tells the merger. -/
def tellsMerger (s : State) (t : Core.Time) (p : PullRequestEvent) (ti : Nat) : State × List Effect :=
  let st := tellMerger { s := recorded s p, effects := [], «at» := t } ti
  (st.s, st.effects)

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
Record) with Result passed for a move on", and "Commit row's Commit" (doc.go:598-601); entry is the run of T's step's
role at T's place with the highest Entry (doc.go:416-417), the run of row. -/
def rowRun (s : State) (T : Task) (row : Row) : StepRecord :=
  { (default : StepRecord) with
    task := T.id, place := T.«at», role := (stepAt T T.«at»).1.role, claim := row.claim,
    entry := ((CaseRules.runThere s.runs T.id T.«at» (stepAt T T.«at»).1.role).getD default).entry,
    result := ResultPassed,
    record := row.record,
    commit := if reviewStep (stepAt T T.«at»).1 && row.decision.state != "" then row.decision.head else row.commit }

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

/-- The whole output doc.go:768-788 gives a pull request event `p` at time `t` in the state `s`: row, the row of T's own
step (`stepRow`), and its cases of a pull request that can change no more. A task whose steps passed is not judged
(`Judged`), so its event records the pull request and changes nothing more. -/
def outcome (s : State) (t : Core.Time) (p : PullRequestEvent) : State × List Effect :=
  -- "changes nothing where p is not Own"
  if ¬ Own s p then (s, [])
  else match namedTask s p with
    -- no task p.Task names: "Anything else changes nothing more"
    | none => (recorded s p, [])
    | some ti =>
      let T := s.tasks.getD ti default
      let row := stepRow s T
      if CaseRules.phaseOf T ≠ Implementing then tellsMerger s t p ti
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

/-- Non-review observations first reset a replacement already loaded for the named task. -/
def replacementPrefix (s : State) («at» : Core.Time) (p : PullRequestEvent) : Stepping :=
  let st : Stepping := { s, effects := [], «at» }
  match taskIndex s.tasks p.task with
  | (ti, true) => (resetForReplacement st ti).2
  | (_, false) => st

def withPrefix (before : Stepping) (out : State × List Effect) : State × List Effect :=
  (out.1, before.effects ++ out.2)

/-- Raw reviews are inert. Other observations run the gate or the named round after the same replacement check. -/
def observedOutcome (s : State) (t : Core.Time) (p : PullRequestEvent) : State × List Effect :=
  if p.cause == CauseReview then (s, [])
  else
    let before := replacementPrefix s t p
    withPrefix before (if p.cause == "" then outcome before.s t p else roundEvent before.s t p)

theorem replacementPrefix_offMerge (s : State) (at_ : Core.Time) (p : PullRequestEvent) (ti : Nat)
    (hn : taskIndex s.tasks p.task = (ti, true))
    (hm : standing (s.tasks.getD ti default) ≠ Merging) :
    replacementPrefix s at_ p = { s, effects := [], «at» := at_ } := by
  have hb : (standing (s.tasks.getD ti default) == Merging) = false := by simpa using hm
  simp only [replacementPrefix, hn, resetForReplacement, replacedAtMerge, hb, Bool.false_and, Bool.not_false,
    Bool.true_or, ↓reduceIte, Id.run_pure]

end PullRequestRules

theorem roundOnly_review : roundOnly CauseReview = false := by decide
theorem roundOnly_gate : roundOnly "" = false := by decide
theorem roundOnly_expiry : roundOnly CauseDeferredReviewExpired = false := by decide

/-- A deferred merge-state answer may finish the read even while verification holds the round. -/
def answersWhileVerifying (s : State) (t : Task) (p : PullRequestEvent) : Bool :=
  let pr := p.pullRequest
  let row := reviewRoundRow s { t with wait := "" }
  let answers := p.cause == CauseMergeState && taskOwnsApproval t pr && deferredFor row pr &&
    (pr.mergeability == MergeabilityMergeable ||
      conflictRound pr && pr.mergeability == MergeabilityConflicting && pr.headChecks == HeadChecksConcluded)
  !(t.wait != WaitVerifying || s.lingers || !roundStands { t with wait := "" } || !s.ownsPullRequest pr || !answers)

def roundSkips (s : State) (p : PullRequestEvent) : Bool :=
  let t := s.tasks.getD (taskIndex s.tasks p.task).1 default
  roundOnly p.cause && !roundStands t && !roundHeld t && !answersWhileVerifying s t p

theorem roundEvent_skips {s : State} {t : Core.Time} {p : PullRequestEvent} (hk : roundSkips s p = true) :
    roundEvent s t p = (s, []) := by
  unfold roundSkips at hk
  simp only [Bool.and_eq_true, Bool.not_eq_true'] at hk
  obtain ⟨⟨⟨hro, hs⟩, hh⟩, hv⟩ := hk
  have hr : (p.cause == CauseReview) = false := by
    apply Bool.eq_false_iff.mpr
    intro he
    rw [beq_iff_eq.mp he, roundOnly_review] at hro
    contradiction
  have he : (p.cause == CauseDeferredReviewExpired) = false := by
    apply Bool.eq_false_iff.mpr
    intro he
    rw [beq_iff_eq.mp he, roundOnly_expiry] at hro
    contradiction
  unfold answersWhileVerifying at hv
  have hv' := congrArg Bool.not hv
  simp only [Bool.not_not, Bool.not_false] at hv'
  unfold roundEvent
  cases hx : taskIndex s.tasks p.task with
  | mk ti found =>
    simp only [hx] at hs hh hv'
    cases found <;>
      simp only [hx, hr, he, hs, hh, hro, hv', Bool.false_eq_true, Bool.not_false, Bool.not_true,
        Bool.and_self, ↓reduceIte, Id.run_pure, Id.run_bind]

open PullRequestRules in
/-- For every pull request event, the step gives the exact output of its observation path. -/
def PullRequestEventRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventPullRequest → stepFn s e = observedOutcome s e.«at» e.pullRequest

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
  have hPassed : (ResultPassed == "") = false := by decide
  simp only [moveOn, moveOnWithApproval, hw, StepRecord.result, beq_self_eq_true, hPassed,
    Bool.false_eq_true, ↓reduceIte]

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
          record := row.record,
          commit := if reviewStep (stepAt T T.«at»).1 && row.decision.state != "" then row.decision.head else row.commit }) := by
  unfold endingOf phaseFinished
  dsimp only [Id.run, pure]
  split <;> rfl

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
    have h' : s.ownsPullRequest p.pullRequest = false :=
      Bool.eq_false_iff.mpr fun h => hown ((own_iff s p).2 h)
    simp [hown, h']
  case pos =>
    have h' : s.ownsPullRequest p.pullRequest = true := (own_iff s p).1 hown
    simp only [hown, not_true_eq_false, ↓reduceIte]
    clear hown
    simp only [Id.run_bind, Id.run_pure, h', Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    clear h'
    rw [taskIndex_eq]
    unfold namedTask
    cases hn : s.tasks.findIdx? (·.id == p.task) with
    | none => rfl
    | some ti =>
      simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte, CaseRules.standing_rule]
      generalize s.tasks.getD ti default = T
      by_cases hs : CaseRules.phaseOf T = Implementing
      · simp only [hs, bne_self_eq_false, Bool.false_eq_true, ne_eq, not_true_eq_false, ↓reduceIte]
        by_cases hP : stepsPassed T = true
        · have hJ : ∀ row, ¬ Judged T row := fun _ h => by rw [h.2.1] at hP; exact absurd hP (by decide)
          simp only [hP, ↓reduceIte, hJ]
          rfl
        have hP' : stepsPassed T = false := by simpa using hP
        simp only [hP', Bool.false_eq_true, ↓reduceIte, CaseRules.entryRun_rule]
        generalize stepRow s T = w
        simp only [endingOf_implementing]
        have hword : (handoffOf Implementing).1 = "implement" := by simp [handoffOf, Implementing, Planning]
        simp only [hword]
        · by_cases hc : w.commit = "" ∧ w.record = ""
          · have hJ : ¬ Judged T w := fun h => h.2.2.elim (fun h' => h' hc.1) (fun h' => h' hc.2)
            simp [hs, hc, hJ]; rfl
          · have hJ : Judged T w := ⟨hs, hP', by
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
                  rw [show rowRun s T w = { (endingOf s T Implementing w
                      ((CaseRules.runThere s.runs T.id T.«at» (stepAt T T.«at»).1.role).getD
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
                    ((CaseRules.runThere s.runs T.id T.«at» (stepAt T T.«at»).1.role).getD
                      default)).2 with result := ResultPassed } from by
                  rw [endingOf_implementing]; rfl, endHold_result, endingOf_implementing]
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
                rw [show rowRun s T w = { (endingOf s T Implementing w
                    ((CaseRules.runThere s.runs T.id T.«at» (stepAt T T.«at»).1.role).getD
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
      · have hb : (CaseRules.phaseOf T != Implementing) = true := by simpa using hs
        simp only [hb, hs, ne_eq, not_false_eq_true, ↓reduceIte]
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

/-- The copy's `step` gives the exact gate or round output, including the replacement writes. -/
theorem pull_request_event_rule : PullRequestEventRule step := by
  intro s e hk
  have h : step s e = pullRequestStep s e.«at» e.pullRequest := by
    simp [step, hk, EventPullRequest, EventReport, EventDelivered]
  rw [h]
  simp only [pullRequestStep, PullRequestRules.observedOutcome, PullRequestRules.withPrefix,
    PullRequestRules.replacementPrefix, PullRequestRules.pullRequestEvent_eq]
  split
  · rfl
  · rfl

theorem pull_request_round_event (s : State) (e : Event) (hk : e.kind = EventPullRequest)
    (hc : e.pullRequest.cause ≠ "") (hr : e.pullRequest.cause ≠ CauseReview) :
    let before := PullRequestRules.replacementPrefix s e.«at» e.pullRequest
    step s e = PullRequestRules.withPrefix before (roundEvent before.s e.«at» e.pullRequest) := by
  rw [pull_request_event_rule s e hk]
  simp [PullRequestRules.observedOutcome, hc, hr]

theorem step_raw_review (s : State) (e : Event) (hk : e.kind = EventPullRequest)
    (hr : e.pullRequest.cause = CauseReview) : step s e = (s, []) := by
  rw [pull_request_event_rule s e hk]
  simp [PullRequestRules.observedOutcome, hr]

namespace PullRequestRules

/-- Task writes by the gate, not counting the earlier replacement check. Away from implementing
they are the merger's approval recovery. An implementation move uses the standing step's row. -/
def GateUsesOwnRow (before : Stepping) (t : Core.Time) (p : PullRequestEvent) (out : State × List Effect) : Prop :=
  let s := before.s
  out.1.tasks ≠ s.tasks →
    ∃ ti, namedTask s p = some ti ∧
      let task := s.tasks.getD ti default
      let row := stepRow s task
      (CaseRules.phaseOf task ≠ Implementing ∧ out = withPrefix before (tellsMerger s t p ti)) ∨
        (Judged task row ∧ (Progress.CompletionsCompleted s → row.completed ≠ 0) ∧
          (row.commit = p.pullRequest.head ∧ out = withPrefix before (moved s t p ti task row) ∨
            SettledAt p.pullRequest row.commit ∧
              (out = withPrefix before (onMainApplied s t p ti task row) ∨
               out = withPrefix before (refused s t p ti task row))))

private theorem gate_uses_own_row (before : Stepping) (t : Core.Time) (p : PullRequestEvent) :
    GateUsesOwnRow before t p (withPrefix before (outcome before.s t p)) := by
  unfold GateUsesOwnRow
  dsimp only
  generalize before.s = s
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
    generalize s.tasks.getD ti default = T
    by_cases hI : CaseRules.phaseOf T ≠ Implementing
    · rw [ite_eq_left hI]
      exact fun _ => Or.inl ⟨hI, rfl⟩
    rw [ite_eq_right hI]
    by_cases hJ : Judged T (stepRow s T)
    · rw [ite_eq_left hJ]
      have hC : Progress.CompletionsCompleted s → (stepRow s T).completed ≠ 0 :=
        fun hc => hc _ (stepRow_kept s T hJ.2.2) hJ.2.2
      by_cases hS : SettledAt p.pullRequest (stepRow s T).commit
      · rw [ite_eq_left hS]
        by_cases hl : s.lingers = false
        · rw [ite_eq_left hl]
          intro _
          refine Or.inr ⟨hJ, hC, Or.inr ⟨hS, ?_⟩⟩
          by_cases hW : WorkOnMain T p
          · rw [ite_eq_left hW]; exact Or.inl rfl
          · rw [ite_eq_right hW]; exact Or.inr rfl
        · rw [ite_eq_right hl]; intro hm; exact (hm rfl).elim
      · rw [ite_eq_right hS]
        by_cases hh : (stepRow s T).commit = p.pullRequest.head
        · rw [ite_eq_left hh]
          by_cases hl : s.lingers = false ∧ Applies p.pullRequest
          · rw [ite_eq_left hl]; exact fun _ => Or.inr ⟨hJ, hC, Or.inl ⟨hh, rfl⟩⟩
          · rw [ite_eq_right hl]; intro hm; exact (hm rfl).elim
        · rw [ite_eq_right hh]
          split <;> (intro hm; exact (hm rfl).elim)
    · rw [ite_eq_right hJ]; intro hm; exact (hm rfl).elim

end PullRequestRules

open PullRequestRules in
/-- Raw reviews change nothing. A named observation runs its round. A gate observation can
move implementation only on the exact completed row, after any loaded replacement reset. -/
def MovesOnOwnRow (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ s e, e.kind = EventPullRequest →
    let p := e.pullRequest
    let before := replacementPrefix s e.«at» p
    if p.cause == CauseReview then stepFn s e = (s, [])
    else if p.cause == "" then GateUsesOwnRow before e.«at» p (stepFn s e)
    else stepFn s e = withPrefix before (roundEvent before.s e.«at» p)

open PullRequestRules in
theorem pull_request_moves_on_own_row : MovesOnOwnRow step := by
  intro s e hk
  rw [pull_request_event_rule s e hk]
  unfold observedOutcome
  by_cases hr : (e.pullRequest.cause == CauseReview) = true
  · simp only [hr, ↓reduceIte]
  · simp only [hr, ↓reduceIte]
    by_cases hc : (e.pullRequest.cause == "") = true
    · simp only [hc, ↓reduceIte]
      exact gate_uses_own_row _ _ _
    · simp only [hc, ↓reduceIte]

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

/-- A task in planning takes the merger branch of the gate, but has no merger to tell. -/
theorem covers_off_implementing :
    CaseRules.phaseOf ((at_ 1).tasks.getD 0 default) ≠ Implementing ∧
    step (at_ 1) (prEvent "a" "h9" true) = tellsMerger (at_ 1) 300 (prEvent "a" "h9" true).pullRequest 0 ∧
    step (at_ 1) (prEvent "a" "h9" true) = (recorded (at_ 1) (prEvent "a" "h9" true).pullRequest, []) := by
  decide +kernel

/-- Own, of a task in planning (not judged): PullRequest becomes p's and nothing more changes. -/
theorem covers_unjudged :
    ¬ Judged ((at_ 1).tasks.getD 0 default) (stepRow (at_ 1) ((at_ 1).tasks.getD 0 default)) ∧
    step (at_ 1) (prEvent "a" "h9" true) = (recorded (at_ 1) (prEvent "a" "h9" true).pullRequest, []) := by
  decide +kernel

/-- At the merge, the saved approval is backed by the reviewer's completed run at `h2`. -/
def atMergeYes : State :=
  let pr := { (at_ 6).pullRequest with task := "a", approval := { yes := true, head := "h2" } }
  let row : Row := { (default : Row) with
    task := "a", place := 4, role := Reviewer, claim := "v", completed := 200, commit := "h2", verdict := VerdictPass,
    decision := { (default : ReviewDecision) with state := DecisionApproved, head := "h2", entry := 1 } }
  { at_ 6 with pullRequest := pr, rows := [row] }

def mergeEvent (head : String) (work : Bool) : Event :=
  let pr := { (at_ 6).pullRequest with head, task := "a" }
  NewPullRequest 300 { task := "a", tells := false, newWork := work, pullRequest := pr }

/-- A merge of main keeps the backed approval and tells the merger to merge the new head. -/
theorem covers_merge_of_main :
    ¬ NewWork atMergeYes (mergeEvent "h9" false).pullRequest ∧
    step atMergeYes (mergeEvent "h9" false) = tellsMerger atMergeYes 300 (mergeEvent "h9" false).pullRequest 0 ∧
    (step atMergeYes (mergeEvent "h9" false)).1.pullRequest.approval.yes = true ∧
    (step atMergeYes (mergeEvent "h9" false)).1.pullRequest.mergerTold = "merge@h9" ∧
    (step atMergeYes (mergeEvent "h9" false)).2.map (fun f => (f.kind, f.message.«to»)) =
      [(EffectRoleMessage, "m")] := by
  decide +kernel

/-- New work clears the previous approval and tells the merger to hold the new head. -/
theorem covers_new_work_resets :
    NewWork atMergeYes (mergeEvent "h9" true).pullRequest ∧
    (step atMergeYes (mergeEvent "h9" true)).1.pullRequest.approval = { yes := false, head := "" } ∧
    (step atMergeYes (mergeEvent "h9" true)).1.pullRequest.resetWhy = newWorkWhy ∧
    (step atMergeYes (mergeEvent "h9" true)).1.pullRequest.mergerTold = "hold@h9" ∧
    (step atMergeYes (mergeEvent "h9" true)).2.map (fun f => (f.kind, f.message.«to»)) =
      [(EffectRoleMessage, "m")] := by
  decide +kernel

def yesEvent : Event :=
  let pr := { held.pullRequest with head := "h9", approval := { yes := true } }
  NewPullRequest 300 { task := "a", tells := false, pullRequest := pr }

/-- An event cannot supply the core's approval, even when it releases a completion at its head. -/
theorem covers_keeps_approval :
    held.pullRequest.approval.yes = false ∧ (step held yesEvent).1.pullRequest.approval.yes = false ∧
    (step held yesEvent).1.tasks.map (·.«at») = [3] := by
  decide +kernel

/-- Without the backing row, an observation can owe a reviewer at the merge without moving implementation. -/
theorem covers_unbacked_approval_recovery :
    let out := step { atMergeYes with rows := [] } (mergeEvent "h9" false)
    out.1.tasks.map (fun t => (t.«at», t.reruns)) = [(6, [4])] ∧
      out.2.any (fun e => e.kind == EffectOweTask && e.owe.role == Reviewer && e.owe.place == 4) = true := by
  decide +kernel

/-- Removing the stale tester may expose a reviewer rerun required by an unbacked approval. -/
example :
    let st : Stepping := {
      s := { atMergeYes with rows := [], tasks := [{ task with «at» := 6, reruns := [3] }] },
      effects := [], «at» := 300 }
    let w : StepRecord := { (default : StepRecord) with task := "a", role := Tester, place := 3, entry := 1 }
    let out := rerunPassed st 0 3 w
    out.s.tasks.map (fun t => (t.«at», t.reruns)) = [(6, [4])] ∧
      out.effects.any (fun e => e.kind == EffectOweTask && e.owe.role == Reviewer && e.owe.place == 4) = true ∧
      (out.effects.headD default).step.result = ResultPassed := by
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
/-- info: 'Workflow.PullRequestRules.covers_off_implementing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_off_implementing
/-- info: 'Workflow.PullRequestRules.covers_merge_of_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_merge_of_main
/-- info: 'Workflow.PullRequestRules.covers_new_work_resets' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_new_work_resets
/-- info: 'Workflow.PullRequestRules.covers_keeps_approval' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.covers_keeps_approval
/--
info: 'Workflow.PullRequestRules.covers_unbacked_approval_recovery' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms PullRequestRules.covers_unbacked_approval_recovery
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
