import Cores.Workflow.CaseRules

/-!
# The rule of a pull request event

doc.go:751-771, the rule's first sentences and its last (its middle, the end of a hold on a pull request that can change
no more, is LEGION's rulings below):

> A PullRequest event p at time t changes nothing where p is not Own: p is Own where its pull request is the task's
> own, the one PullRequest holds (PullRequest is held, its State not empty, and p's pull request has its Repo and its
> Number). Otherwise PullRequest becomes p's, the row the record holds after its handler's write, and T, the task
> p.Task names, is judged where it stands in implementing, its steps not passed (a passed task holds no completion, on
> main or not, and its event moves nothing), and row, the implementer's row at rolePlace(T, implementer), holds a
> completion (a Commit or a Record): [...] Else at p's Head equal to row's Commit, T moves on as a report's move does,
> carrying row's report under the implement word, telling Owner phase-finished and ending row's run, where the tree
> does not linger and PullRequest lets an implementation move or is merged, and MovedAt is t; at another head, where
> p.Tells and PullRequest is open, notice (pull-request-missing) to Owner. While the tree lingers, nothing ends a
> hold. Anything else changes nothing more.

INFRA-3570 spec v117, R13, with the owner's answer to D7 (INFRA-3570 ask cb294037), restates "PullRequest
becomes p's": PullRequest becomes p's with the fields the core alone writes kept from the state (its approval, why it
last reset, the merger's mark and the reviews it consumed), and its approval reads no, with why, where it read yes and p
carries new work at a new head (`recorded`). A8 adds a case before T is judged: where T stands off implementing, the
merger is told what PullRequest now reads (`tellsMerger`, the copy's `tellMerger`), so a merge of main at the merge moves
the merger's mark to the new head.

Before S1 the engine computed Own (`ownOfTask`, `workflow/pullrequest.go`) and the core trusted the flag. The event
carries the row the record holds (workflowcore's `Events.PullRequest`), and the loader reads PullRequest by the engine's
rule (the pull request of the task's applicable run, else the task's own row), so Own is identity: Repo and Number,
nothing else (`State.ownsPullRequest`, Go's `State.OwnsPullRequest`).

LEGION's rulings of 2026-12-18, the rule's middle (doc.go:757-768), add the cases of a pull request that can change no
more: at row's Commit a pull request merged into any branch applies the completion too (15:40Z, `Applies`); where
PullRequest is closed without merging, or merged at another head (`SettledAt`), and the tree does not linger, the event
ends the hold as the refusal the completion would have had (16:29Z and 17:48Z, `refused`), or as work on main where
T's work is on main (20:12Z, `onMainApplied`).

`PullRequestEventRule stepFn` states this rule over a step function, at every state and every pull request event of
the implementing gate's own (no `cause`), with the whole output of each case, the state and every effect
(`PullRequestRules.outcome`), the normal projection, word for word as before INFRA-3570's S3b; then S3b's technical
suffix, exactly (`technicalAfter`): the step reconciles the technical reads the fact found (Go `Step`,
`reconcileTechnicalReads`, `core/workflow/techread.go` at ee3ef0f9), so even a fact of no other effect can drop a stale
deferral from a reviewer's row and moot its `technical_read` episode. A fact with no cause asks no read of GitHub's
merge state (`readMergeState_gate`). `pull_request_event_rule` proves that the copy's `step` meets it, and
`rule_determines` proves that two step functions that meet it agree at every pull request event. `PullRequestOwn`
states the derived gate alone over every state (`OwnOnly`) with the table of cases the Go note lists.

S3b's dispatch of a pull request fact (`routed`, Go `pullRequestStep`): an observation only a technical read reads
(`technicalOnly`: CI settlement, review requests, a draft observation) changes nothing of its own; the gate's own event,
a draft observation of a synchronize, and a synchronize at the head the record held before the fact (`gateRead`) are
the implementing gate's (`pullRequestEvent`); every other fact is the round's (`roundEvent`). After it comes the read of
GitHub's merge state the fact owes (`readAsked`), then the technical suffix. `step_pull_request` proves that order.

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

/-- The copy's `State.ownsPullRequest` is `Own`. -/
theorem own_iff (s : State) (p : PullRequestEvent) : Own s p ↔ s.ownsPullRequest p.pullRequest = true := by
  unfold Own State.ownsPullRequest
  simp [Bool.and_eq_true, bne_iff_ne, beq_iff_eq, and_assoc]

/-- doc.go:668, "T, the task p.Task names": the index in `s.tasks` of the first task with the id `p.task`. -/
def namedTask (s : State) (p : PullRequestEvent) : Option Nat := s.tasks.findIdx? (·.id == p.task)

/-- doc.go:669, "row, the implementer's row at rolePlace(T, implementer)", and doc.go:416, "the zero row where none
is kept". -/
def implementerRow (s : State) (T : Task) : Row :=
  (s.rows.find? fun w => w.task == T.id && w.place == CaseRules.rolePlaceOf T Implementer && w.role == Implementer).getD
    default

/-- doc.go:754-756: T "is judged where it stands in implementing" (phase(T), doc.go:409-411), "its steps not passed (a
passed task holds no completion, on main or not, and its event moves nothing)", and row "holds a completion (a Commit or
a Record)". A task's steps passed where it is passed, verifying or done (`stepsPassed`), whatever role its last step
has. -/
def Judged (T : Task) (row : Row) : Prop :=
  CaseRules.phaseOf T = Implementing ∧ stepsPassed T = false ∧ (row.commit ≠ "" ∨ row.record ≠ "")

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

/-- The whole output doc.go:751-771 gives a pull request event `p` at time `t` in the state `s`, with R13 v117's
PullRequest (`recorded`), A8's tell of the merger off implementing (`tellsMerger`), and LEGION's rulings of 2026-12-18
15:40Z, 16:29Z, 17:48Z and 20:12Z on a pull request that can change no more, in the copy's order. A task whose steps
passed is not judged (`Judged`), so its event records the pull request and changes nothing more. -/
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

/-! ## S3b: the dispatch of a pull request fact, the read it owes and the technical suffix

INFRA-3570's S3b (Go `pullRequestStep`, `ReadPullRequestMergeState` and `Step`'s `reconcileTechnicalReads`,
`core/workflow/merge_read.go` and `techread.go` at ee3ef0f9), copied in `Step.lean`. These name its parts so that each
rule states the normal projection, a fact's own output, apart from the technical parts that follow it. -/

/-- An observation only a technical read reads (Go `pullRequestStep`): a CI settlement, a change of the review
requests, a draft observation. It changes nothing of its own. -/
def technicalOnly (cause : String) : Bool :=
  cause == CauseChecks || cause == CauseReviewRequests || cause == CauseDraftObserved

/-- A fact the implementing gate takes (Go `pullRequestStep`): its own event (no cause), a draft observation of a
synchronize, and a synchronize at the head the record held before the fact (`changedReadHead`). -/
def gateRead (s : State) (p : PullRequestEvent) : Bool :=
  p.cause == "" || p.cause == CauseSynchronizedDraftObserved || p.cause == CauseSynchronized && !changedReadHead s p

/-- The dispatch of a pull request fact `p` at `at` in `s` (Go `pullRequestStep`): nothing of its own for a technical
observation (`technicalOnly`), the implementing gate's (`pullRequestEvent`) for what `gateRead` names, else the
round's (`roundEvent`). -/
def routed (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect :=
  if technicalOnly p.cause then (s, [])
  else if gateRead s p then pullRequestEvent s «at» p
  else roundEvent s «at» p

/-- The read of GitHub's merge state a pull request fact `p` owes (Go `ReadPullRequestMergeState`), after its own output:
read_merge_state of `p`'s pull request where `readPullRequestMergeState` holds in the state that output leaves; else the
output as it is. -/
def readAsked («at» : Core.Time) (p : PullRequestEvent) : State × List Effect → State × List Effect
  | (s, effects) =>
    if !readPullRequestMergeState s «at» p then (s, effects)
    else
      let st := askReadMergeState { s, effects, «at» } p.pullRequest
      (st.s, st.effects)

/-- S3b's technical suffix of a fact `e` from the state `before`, after the fact's output (Go `Step`): where that output
ends in a refusal, nothing follows; else `reconcileTechnicalReads`: each reviewer's row `before` holds with a deferred
episode that the fact left unwanted (`technicalReadTask`), moved off its pull request and head (`deferredFor`), or whose
handoff record or version changed, loses its deferral (`withoutDeferred`), and its `technical_read` episode is mooted
`NoLongerWanted` unless the fact closed it; each technical read `before` names that no row holds is mooted. -/
def technicalAfter (before : State) (e : Event) : State × List Effect → State × List Effect
  | (next, effects) =>
    if effects.getLast?.any (fun f => f.kind == EffectRefuse) then (next, effects)
    else
      let st := reconcileTechnicalReads { s := next, effects, «at» := e.«at» } before e
      (st.s, st.effects)

/-- S3b (Go `roundEvent`, `answerTechnicalRead`): at a read of GitHub's merge state (`merge_state`) of a task `s`
holds, the read answers each deferred technical read of that task it decides (GitHub would merge, or it confirms the
conflict once the head's checks concluded), closing it `answered`; else the stepping from `s`, with no effects. -/
def answeredBy (s : State) («at» : Core.Time) (p : PullRequestEvent) : Stepping :=
  if (taskIndex s.tasks p.task).2 && p.cause == CauseMergeState then
    answerTechnicalRead { s, effects := [], «at» } (s.tasks.getD (taskIndex s.tasks p.task).1 default).id p.pullRequest
  else { s, effects := [], «at» }

end PullRequestRules

open PullRequestRules in
/-- doc.go:667-674 over a step function `stepFn`: at every state `s` and every pull request event `e` of the implementing
gate's own (`cause` ""), the output is the whole output the rule gives `e`'s pull request event at `e`'s time
(`PullRequestRules.outcome`), the normal projection, then S3b's technical suffix from `s` (`technicalAfter`, Go `Step`'s
`reconcileTechnicalReads`). Restated for S3b (old form: `stepFn s e = outcome s e.«at» e.pullRequest`, which a fact that
finds a stale technical read no longer meets). S3 widens the event to "a pull request of task T changed as the round
reads it" (`plan-one-decider-runner.md`, 1.4 row 3; LEGION's Q5,
dispatch://INFRA-3570/comment/c09f8419-5c62-4204-981c-4a1ccdb21606): an event with a cause is dispatched by `routed`
(`pull_request_round_event`), and the round's guarantees `Round.lean` states. -/
def PullRequestEventRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventPullRequest → e.pullRequest.cause = "" →
    stepFn s e = technicalAfter s e (outcome s e.«at» e.pullRequest)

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
      simp only []
      generalize s.tasks.getD ti default = T
      simp only [CaseRules.standing_rule, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      by_cases hs : CaseRules.phaseOf T = Implementing
      case neg =>
        have hs' : (CaseRules.phaseOf T != Implementing) = true := by simpa using hs
        simp only [hs', hs, ne_eq, not_false_eq_true, ↓reduceIte]
        rfl
      simp only [hs, ne_eq, not_true_eq_false, ↓reduceIte]
      by_cases hP : stepsPassed T = true
      · have hJ : ∀ row, ¬ Judged T row := fun _ h => by rw [h.2.1] at hP; exact absurd hP (by decide)
        simp only [hP, ↓reduceIte, hJ]
        rfl
      have hP' : stepsPassed T = false := by simpa using hP
      simp only [hP', Bool.false_eq_true, ↓reduceIte]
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
        by_cases hc : w.commit = "" ∧ w.record = ""
        · have hJ : ¬ Judged T w := fun h => h.2.2.elim (fun h' => h' hc.1) (fun h' => h' hc.2)
          simp [hc, hJ]; rfl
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
          simp only [hc', Bool.false_eq_true, ↓reduceIte]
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
                rw [recorded_eq, show rowRun s T w = { (endingOf s T Implementing w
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
              rw [recorded_eq, show rowRun s T w = { (endingOf s T Implementing w
                  ((CaseRules.runThere s.runs T.id (CaseRules.rolePlaceOf T Implementer) Implementer).getD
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
              rw [recorded_eq, show rowRun s T w = { (endingOf s T Implementing w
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

/-! ### S3b's parts, as the copy computes them -/

/-- The copy's `pullRequestStep` is the read the fact owes after its dispatch. -/
theorem pullRequestStep_eq (s : State) (t : Core.Time) (p : PullRequestEvent) :
    pullRequestStep s t p = readAsked t p (routed s t p) := by
  first
    | rfl
    | (unfold pullRequestStep routed technicalOnly gateRead
       generalize (if (p.cause == CauseChecks || p.cause == CauseReviewRequests || p.cause == CauseDraftObserved) = true
          then ((s, []) : State × List Effect)
          else if (p.cause == "" || p.cause == CauseSynchronizedDraftObserved ||
            p.cause == CauseSynchronized && !changedReadHead s p) = true then pullRequestEvent s t p
          else roundEvent s t p) = x
       obtain ⟨a, b⟩ := x
       rfl)

/-- A fact with no cause owes no read of GitHub's merge state: `readPullRequestMergeState` names a cause for every read
it owes. -/
theorem readMergeState_gate (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : p.cause = "") :
    readPullRequestMergeState s t p = false := by
  unfold readPullRequestMergeState
  cases hr : readPullRequest s p.pullRequest with
  | none => rfl
  | some v =>
    obtain ⟨pr, own⟩ := v
    simp (config := { decide := true }) [hc, CauseBasePushed, CauseOpened, CauseSynchronized, CauseSynchronizedDraft,
      CauseSynchronizedDraftObserved, CauseChecks, CausePush, CauseReview, CauseDraft, CauseDraftObserved,
      CauseReviewRequests]

theorem technicalOnly_empty {p : PullRequestEvent} (hc : p.cause = "") : technicalOnly p.cause = false := by
  rw [hc]; decide

theorem gateRead_empty (s : State) {p : PullRequestEvent} (hc : p.cause = "") : gateRead s p = true := by
  unfold gateRead
  rw [hc]
  simp

theorem routed_technical {s : State} {t : Core.Time} {p : PullRequestEvent} (h : technicalOnly p.cause = true) :
    routed s t p = (s, []) := by
  unfold routed
  rw [if_pos h]

theorem routed_gate {s : State} {t : Core.Time} {p : PullRequestEvent} (ht : technicalOnly p.cause = false)
    (hg : gateRead s p = true) : routed s t p = pullRequestEvent s t p := by
  unfold routed
  rw [if_neg (show ¬ (technicalOnly p.cause = true) by rw [ht]; decide), if_pos hg]

theorem routed_round {s : State} {t : Core.Time} {p : PullRequestEvent} (ht : technicalOnly p.cause = false)
    (hg : gateRead s p = false) : routed s t p = roundEvent s t p := by
  unfold routed
  rw [if_neg (show ¬ (technicalOnly p.cause = true) by rw [ht]; decide),
    if_neg (show ¬ (gateRead s p = true) by rw [hg]; decide)]

/-- A fact with no cause asks nothing after its own output. -/
theorem readAsked_gate {t : Core.Time} {p : PullRequestEvent} (hc : p.cause = "") (out : State × List Effect) :
    readAsked t p out = out := by
  obtain ⟨s', fx⟩ := out
  simp only [readAsked, readMergeState_gate s' t p hc, Bool.not_false, eq_self_iff_true, ↓reduceIte]

/-- The copy's `step` at a fact it reconciles after (Go `Step`: a pull request, settle, settle-start or await fact, an
agent-available fact of the state's generation, a start's work point): the fact's own step (`stepEvent`), then the
technical suffix from the state the fact found (`technicalAfter`). -/
theorem step_reconciled (s : State) (e : Event)
    (hw : (e.kind == EventWorkPoint && e.point.kind == ObligationTechnicalRead) = false)
    (hr : ([EventPullRequest, EventSettle, EventSettleStart, EventAwaitAgent].contains e.kind ||
      e.kind == EventAgentAvailable && e.agentGeneration == s.generation ||
      e.kind == EventWorkPoint && e.point.kind == "start") = true) :
    step s e = technicalAfter s e (stepEvent s e) := by
  unfold step
  simp only [hw, Bool.false_eq_true, ↓reduceIte]
  generalize stepEvent s e = out
  obtain ⟨next, effects⟩ := out
  simp only [technicalAfter, hr, Bool.not_true, Bool.false_or]

/-- The copy's `step` at a pull request fact: the dispatch (`routed`), the read it owes (`readAsked`), then the
technical suffix from the state the fact found (`technicalAfter`). -/
theorem step_pull_request (s : State) (e : Event) (hk : e.kind = EventPullRequest) :
    step s e = technicalAfter s e (readAsked e.«at» e.pullRequest (routed s e.«at» e.pullRequest)) := by
  have hw : (e.kind == EventWorkPoint && e.point.kind == ObligationTechnicalRead) = false := by
    rw [hk, show (EventPullRequest == EventWorkPoint) = false from by decide, Bool.false_and]
  have hs : stepEvent s e = pullRequestStep s e.«at» e.pullRequest := by
    have a1 : (e.kind == EventReport) = false := by rw [hk]; decide
    have a2 : (e.kind == EventDelivered) = false := by rw [hk]; decide
    have a3 : (e.kind == EventPullRequest) = true := by rw [hk]; decide
    unfold stepEvent
    simp only [a1, a2, a3, Bool.false_eq_true, ↓reduceIte]
  have hr : ([EventPullRequest, EventSettle, EventSettleStart, EventAwaitAgent].contains e.kind ||
      e.kind == EventAgentAvailable && e.agentGeneration == s.generation ||
      e.kind == EventWorkPoint && e.point.kind == "start") = true := by
    rw [hk, show [EventPullRequest, EventSettle, EventSettleStart, EventAwaitAgent].contains EventPullRequest = true
      from by decide, Bool.true_or, Bool.true_or]
  rw [← pullRequestStep_eq, ← hs]
  exact step_reconciled s e hw hr

/-- The copy's implementing gate changes nothing at a pull request that is not the task's own. -/
theorem pullRequestEvent_foreign {s : State} {t : Core.Time} {p : PullRequestEvent}
    (hb : s.ownsPullRequest p.pullRequest = false) : pullRequestEvent s t p = (s, []) := by
  rw [pullRequestEvent_eq]
  have hn : ¬ Own s p := fun h => absurd (hb.symm.trans ((own_iff s p).1 h)) (by decide)
  unfold outcome
  simp only [hn, not_false_eq_true, ↓reduceIte]

/-- What `answerTechnicalRead` keeps: every task, the pull request, the linked pull requests and the time. -/
def Keeps (a b : Stepping) : Prop :=
  b.s.tasks = a.s.tasks ∧ b.s.pullRequest = a.s.pullRequest ∧ b.s.linked = a.s.linked ∧ b.«at» = a.«at»

theorem Keeps.refl (a : Stepping) : Keeps a a := ⟨rfl, rfl, rfl, rfl⟩

theorem Keeps.trans {a b c : Stepping} (h1 : Keeps a b) (h2 : Keeps b c) : Keeps a c :=
  ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, h2.2.2.1.trans h1.2.2.1, h2.2.2.2.trans h1.2.2.2⟩

theorem closeTechnicalRead_keeps (st : Stepping) (row : Row) : Keeps st (closeTechnicalRead st row) := by
  unfold Keeps closeTechnicalRead
  dsimp only
  cases h : ((technicalReadRef st.s.issue row).episode == 0) <;> exact ⟨rfl, rfl, rfl, rfl⟩

theorem answerTechnicalRead_keeps (st : Stepping) (task : String) (pr : PullRequest) :
    Keeps st (answerTechnicalRead st task pr) := by
  unfold answerTechnicalRead
  split
  · exact Keeps.refl st
  · suffices h : ∀ (rows : List Row) (x : Stepping), Keeps x (rows.foldl (fun st row =>
        if row.task == task && row.role == Reviewer && row.decision.deferred != default &&
          deferredFor row pr then closeTechnicalRead st row else st) x) from h st.s.rows st
    intro rows
    induction rows with
    | nil => intro x; exact Keeps.refl x
    | cons row rows ih =>
      intro x
      rw [List.foldl_cons]
      refine Keeps.trans ?_ (ih _)
      dsimp only
      split
      · exact closeTechnicalRead_keeps x row
      · exact Keeps.refl x

theorem answeredBy_keeps (s : State) (t : Core.Time) (p : PullRequestEvent) :
    Keeps { s, effects := [], «at» := t } (answeredBy s t p) := by
  unfold answeredBy
  split
  · exact answerTechnicalRead_keeps _ _ _
  · exact Keeps.refl _

theorem answeredBy_tasks (s : State) (t : Core.Time) (p : PullRequestEvent) :
    (answeredBy s t p).s.tasks = s.tasks := (answeredBy_keeps s t p).1

theorem answeredBy_pullRequest (s : State) (t : Core.Time) (p : PullRequestEvent) :
    (answeredBy s t p).s.pullRequest = s.pullRequest := (answeredBy_keeps s t p).2.1

/-- Off a read of GitHub's merge state nothing is answered. -/
theorem answeredBy_other {s : State} {t : Core.Time} {p : PullRequestEvent} (hm : p.cause ≠ CauseMergeState) :
    answeredBy s t p = { s, effects := [], «at» := t } := by
  have h : (p.cause == CauseMergeState) = false := by simpa using hm
  unfold answeredBy
  rw [h, Bool.and_false]
  rfl

end PullRequestRules

/-- The copy's `step` meets doc.go:667-674, with S3b's technical suffix. -/
theorem pull_request_event_rule : PullRequestEventRule step := by
  intro s e hk hc
  rw [PullRequestRules.step_pull_request s e hk,
    PullRequestRules.routed_gate (PullRequestRules.technicalOnly_empty hc) (PullRequestRules.gateRead_empty s hc),
    PullRequestRules.readAsked_gate hc, PullRequestRules.pullRequestEvent_eq]

/-- S3: the copy's `step` at a fact S3b's dispatch gives the round (`routed`: neither an observation only a technical
read reads nor one the implementing gate takes) is the round's `roundEvent`, then the read the fact owes, then the
technical suffix. Restated for S3b (old form: `(hc : e.pullRequest.cause ≠ "") : step s e = roundEvent s e.«at»
e.pullRequest`). -/
theorem pull_request_round_event (s : State) (e : Event) (hk : e.kind = EventPullRequest)
    (ht : PullRequestRules.technicalOnly e.pullRequest.cause = false)
    (hg : PullRequestRules.gateRead s e.pullRequest = false) :
    step s e = PullRequestRules.technicalAfter s e
      (PullRequestRules.readAsked e.«at» e.pullRequest (roundEvent s e.«at» e.pullRequest)) := by
  rw [PullRequestRules.step_pull_request s e hk, PullRequestRules.routed_round ht hg]

/-- The widened event `p` is a fact only the review round reads (`roundOnly`) of the task it names, whose round neither
stands nor is held from its place: `roundEvent`'s first guard, which returns the state with no effects (Go
`core/workflow/approval.go:714-749` at CoreDeletions-2's 1d26d7c0; 8b3e3a2f and bd5c72a4). -/
def roundSkips (s : State) (p : PullRequestEvent) : Bool :=
  roundOnly p.cause && !roundStands (s.tasks.getD (taskIndex s.tasks p.task).1 default) &&
    !roundHeld (s.tasks.getD (taskIndex s.tasks p.task).1 default)

/-- A review event or the implementing gate's own event (no cause) is no fact only the round reads. -/
theorem roundOnly_review : roundOnly CauseReview = false := by decide

theorem roundOnly_gate : roundOnly "" = false := by decide

/-- `roundEvent` at a fact only the review round reads where the task's round neither stands nor is held: only the
read's answer of a deferred technical read (`answeredBy`, S3b), so nothing at all off a read of GitHub's merge state.
Restated for S3b (old form: `roundEvent s t p = (s, [])`). -/
theorem roundEvent_skips {s : State} {t : Core.Time} {p : PullRequestEvent} (hk : roundSkips s p = true) :
    roundEvent s t p = ((PullRequestRules.answeredBy s t p).s, (PullRequestRules.answeredBy s t p).effects) := by
  unfold roundSkips at hk
  unfold roundEvent PullRequestRules.answeredBy
  cases hx : taskIndex s.tasks p.task with
  | mk ti found =>
    simp only [hx] at hk
    cases found
    · simp only [Bool.not_false, Bool.false_and, Bool.false_eq_true, eq_self_iff_true, ↓reduceIte, Id.run_pure]
    · simp only [hk, Bool.not_true, Bool.true_and, Bool.false_eq_true, eq_self_iff_true, ↓reduceIte, Id.run_pure]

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

/-- A state whose table holds a `technical_read` episode (7) that no row holds, task `gone`'s; the state holds its own
pull request `acme/widgets#42` open at `h2`. -/
def orphaned : State :=
  { (default : State) with
    issue := "LEG-7",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, repo := "acme/widgets", number := 42,
                                                  head := "h2" },
    technicalReads := [⟨ObligationTechnicalRead, "LEG-7/gone/1/technical-read", 7⟩] }

/-- The implementing gate's own event (no cause) of `orphaned`'s pull request, naming a task the state does not hold. -/
def plainFact : Event :=
  NewPullRequest 200 { (default : PullRequestEvent) with task := "gone", pullRequest := orphaned.pullRequest }

/-- S3b's technical suffix at a fact with no cause: the rule's normal output records the pull request and moves
nothing, and the suffix moots the episode no row holds and forgets it. -/
theorem covers_reconciles :
    outcome orphaned 200 plainFact.pullRequest = (recorded orphaned plainFact.pullRequest, []) ∧
    (step orphaned plainFact).2.map (fun f => (f.kind, f.moot.episode)) = [(EffectMoot, 7)] ∧
    (step orphaned plainFact).1.technicalReads = [] := by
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
