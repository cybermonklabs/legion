import Cores.Workflow.CaseRules

/-!
# The rule of a pull request event

doc.go:667-674:

> A PullRequest event p at time t changes nothing where p is not Own. Otherwise PullRequest becomes p's, the write
> its handler made, and T, the task p.Task names, is judged where it stands in implementing and row, the
> implementer's row at rolePlace(T, implementer), holds a completion (a Commit or a Record): at p's Head equal to
> row's Commit, T moves on as a report's move does, carrying row's report under the implement word, telling Owner
> phase-finished and ending row's run, where the tree does not linger and PullRequest lets an implementation move,
> and MovedAt is t; at another head, where p.Tells and PullRequest is open, notice (pull-request-missing) to Owner.
> Anything else changes nothing more.

LEGION's rule of 2026-12-18 03:02Z (#10082), which doc.go:667-674 does not hold yet: row is the row of T's own step where
it stands, `stepRow` (the row the settle of the attestations reads), not the implementer's row at rolePlace(T,
implementer), and the run the move ends is that step's run. Where T stands at an implementer's step the two rows are one
row; where T stands at an implementing step of another role, the implementer's row is that role's row of no step or of
another place, and no step moves on it.

`PullRequestEventRule stepFn` states this rule over a step function, at every state and every pull request event,
with the whole output of each case, the state and every effect (`PullRequestRules.outcome`).
`pull_request_event_rule` proves that the copy's `step` meets it, and `rule_determines` proves that two step
functions that meet it agree at every pull request event. `MovesOnOwnRow stepFn` states LEGION's rule as a guarantee:
a pull request event moves a task only on a completed row of the task's own current step, and
`pull_request_moves_on_own_row` proves that the copy's `step` meets it.

The rule uses terms that doc.go defines in other lines, read from doc.go in `CaseRules`: phase(T) is
`CaseRules.phaseOf` (doc.go:409-411), entry, the run of a role at a place with the highest Entry, is
`CaseRules.runThere` (doc.go:416-417); `CaseRules` proves each equal to the copy's `standing` and `entryRun`. The
phase-finished notice and the end of a run are as doc.go:558-559 and doc.go:596-601 name them, and "moves on as a
report's move does" is the copy's `moveOn` (To move on, doc.go:555-566). This module states from doc.go the task a pull
request event names, when T is judged, when a pull request lets an implementation move, and each effect the rule names.
-/

namespace Workflow

namespace PullRequestRules

/-- doc.go:668, "T, the task p.Task names": the index in `s.tasks` of the first task with the id `p.task`. -/
def namedTask (s : State) (p : PullRequestEvent) : Option Nat := s.tasks.findIdx? (·.id == p.task)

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

/-- doc.go:667-668: "PullRequest becomes p's, the write its handler made". -/
def recorded (s : State) (p : PullRequestEvent) : State := { s with pullRequest := p.pullRequest }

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
role at T's place with the highest Entry (doc.go:416-417), the run of row (LEGION 2026-12-18 03:02Z). -/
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
/-- LEGION's rule of 2026-12-17 22:52Z (INFRA-3570), which doc.go:667-674 does not hold yet: no step changes a task
whose own pull request merged to main except to close it, so a task whose steps passed and whose own pull request
merged to main (`onMain`, a merge into another issue's branch is none) stands as on main, and its own
pull request's event moves nothing. -/
def StandsOnMain (T : Task) : Prop := onMain T = true ∧ stepsPassed T = true

instance (T : Task) : Decidable (StandsOnMain T) := by unfold StandsOnMain; infer_instance

/-- The whole output doc.go:667-674 gives a pull request event `p` at time `t` in the state `s`, with LEGION's case
of a task that stands as on main (`StandsOnMain`) and LEGION's row, the row of T's own step (`stepRow`). -/
def outcome (s : State) (t : Core.Time) (p : PullRequestEvent) : State × List Effect :=
  -- "changes nothing where p is not Own"
  if p.own = false then (s, [])
  else match namedTask s p with
    -- no task p.Task names: "Anything else changes nothing more"
    | none => (recorded s p, [])
    | some ti =>
      let T := s.tasks.getD ti default
      -- LEGION 2026-12-18 03:02Z (#10082): the row of T's own step where it stands
      let row := stepRow s T
      -- LEGION 2026-12-17 22:52Z: a task that stands as on main is not moved
      if StandsOnMain T then (recorded s p, [])
      else if Judged T row then
        if row.commit = p.pullRequest.head then
          -- "where the tree does not linger and PullRequest lets an implementation move"
          if s.lingers = false ∧ LetsMove p.pullRequest then moved s t p ti T row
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

theorem default_commit : (default : Row).commit = "" := rfl
theorem default_record : (default : Row).record = "" := rfl

/-- The copy's `pullRequestEvent` gives the rule's whole output. -/
theorem pullRequestEvent_eq (s : State) (t : Core.Time) (p : PullRequestEvent) :
    pullRequestEvent s t p = outcome s t p := by
  unfold pullRequestEvent outcome
  cases hown : p.own
  · rfl
  · simp only [Id.run, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    rw [taskIndex_eq]
    unfold namedTask
    cases hn : s.tasks.findIdx? (·.id == p.task) with
    | none => rfl
    | some ti =>
      simp only []
      generalize s.tasks.getD ti default = T
      by_cases hM : StandsOnMain T
      · have hM' : (onMain T && stepsPassed T) = true := by
          simp only [Bool.and_eq_true]; exact hM
        simp only [hM', hM, ↓reduceIte, ite_self]
        rfl
      have hM' : (onMain T && stepsPassed T) = false := by
        cases h1 : onMain T <;> cases h2 : stepsPassed T <;> simp_all [StandsOnMain]
      simp only [hM', hM, Bool.false_eq_true, ↓reduceIte]
      simp only [CaseRules.standing_rule, CaseRules.entryRun_rule]
      generalize stepRow s T = w
      simp only [endingOf_implementing]
      have hword : (handoffOf Implementing).1 = "implement" := by simp [handoffOf, Implementing, Planning]
      simp only [hword]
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
                  ((CaseRules.runThere s.runs T.id T.«at» (stepAt T T.«at»).1.role).getD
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

end PullRequestRules

/-- The copy's `step` meets doc.go:667-674. -/
theorem pull_request_event_rule : PullRequestEventRule step := by
  intro s e hk
  have h : step s e = pullRequestEvent s e.«at» e.pullRequest := by
    unfold step
    simp [hk, EventPullRequest, EventReport, EventDelivered]
  rw [h, PullRequestRules.pullRequestEvent_eq]

/-! ## LEGION's rule as a guarantee: a task moves only on its own step's completed row -/

namespace PullRequestRules

/-- Every kept row that holds a completion (a Commit or a Record) completed (Completed above 0, doc.go:16): the
loader's contract, with a count before deploy, by LEGION's decision (D) of 2026-12-18 03:02Z (#10082). The copy's
writers keep this shape: a report writes a row's Commit, Record and Completed together (`report`), and an entry clears
all three (`enteredRow`). A row the record kept from before Completed was written, or a completion at time 0, does not
have it, and the count before deploy finds such rows. -/
def CompletionsCompleted (s : State) : Prop :=
  ∀ w ∈ s.rows, (w.commit ≠ "" ∨ w.record ≠ "") → w.completed ≠ 0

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

end PullRequestRules

open PullRequestRules in
/-- LEGION's rule of 2026-12-18 03:02Z (#10082) over a step function `stepFn`: a pull request event moves a task only
on a completed row of the task's own current step. At every state `s` and every pull request event `e`, an output
whose tasks differ from `s`'s is the move of T, the task `e` names, on `stepRow s T`, the row of T's step where it
stands: T is judged (it stands in implementing and that row holds a completion, a Commit or a Record, doc.go:669),
that row's Commit is the pull request's Head, that row completed (Completed above 0) under the loader's contract
`CompletionsCompleted` (LEGION's decision (D), 2026-12-18 03:02Z), and the output is T's move carrying that row's
report and ending that step's run. -/
def MovesOnOwnRow (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventPullRequest → (stepFn s e).1.tasks ≠ s.tasks →
    ∃ ti, namedTask s e.pullRequest = some ti ∧
      Judged (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default)) ∧
      (stepRow s (s.tasks.getD ti default)).commit = e.pullRequest.pullRequest.head ∧
      (CompletionsCompleted s → (stepRow s (s.tasks.getD ti default)).completed ≠ 0) ∧
      stepFn s e = moved s e.«at» e.pullRequest ti (s.tasks.getD ti default) (stepRow s (s.tasks.getD ti default))

open PullRequestRules in
/-- The copy's `step` meets LEGION's rule: a pull request event moves a task only on a completed row of the task's own
current step. -/
theorem pull_request_moves_on_own_row : MovesOnOwnRow step := by
  intro s e hk
  rw [pull_request_event_rule s e hk]
  generalize e.«at» = t
  generalize e.pullRequest = p
  unfold outcome
  by_cases ho : p.own = false
  · rw [ite_eq_left ho]; intro hm; exact (hm rfl).elim
  rw [ite_eq_right ho]
  cases hn : namedTask s p with
  | none => intro hm; exact (hm rfl).elim
  | some ti =>
    refine fun hm => ⟨ti, rfl, ?_⟩
    revert hm
    dsimp only
    generalize s.tasks.getD ti default = T
    by_cases hM : StandsOnMain T
    · rw [ite_eq_left hM]; intro hm; exact (hm rfl).elim
    rw [ite_eq_right hM]
    by_cases hJ : Judged T (stepRow s T)
    · rw [ite_eq_left hJ]
      by_cases hh : (stepRow s T).commit = p.pullRequest.head
      · rw [ite_eq_left hh]
        by_cases hl : s.lingers = false ∧ LetsMove p.pullRequest
        · rw [ite_eq_left hl]
          exact fun _ => ⟨hJ, hh, fun hc => hc _ (stepRow_kept s T hJ.2) hJ.2, rfl⟩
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
    commit := "h2", body, write := if body = "" then WriteNone else WriteWritten, record := "rec",
    version := 1, session := "s" }

def implementer : Report := by_ Implementer "i" 1 "{}"

end Witness

open Witness

/-- The implementer's pass at `h9`, a head the pull request, open at `h2`, does not hold. -/
def heldPass : Report := { implementer with gitHubUnread := true, commit := "h9" }

/-- The state the held pass leaves: task `a` held in implementing (doc.go:533-536). -/
def held : State := (step (at_ 2) (NewReport 200 heldPass)).1

/-- A pull request event of the task `task`, at the head `head`, of held's pull request. -/
def prEvent (task head : String) (own tells : Bool) : Event :=
  NewPullRequest 300 { task, own, tells, pullRequest := { held.pullRequest with head } }

/-- Task `a` and the row of its own step, the implementer's at place 2, of `held`. -/
def heldTask : Task := held.tasks.getD 0 default
def heldRow : Row := stepRow held heldTask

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
    (prEvent "a" "h9" true false).pullRequest.own = true ∧ namedTask held (prEvent "a" "h9" true false).pullRequest = some 0 ∧
    Judged heldTask heldRow ∧ heldRow.commit = (prEvent "a" "h9" true false).pullRequest.pullRequest.head ∧
    held.lingers = false ∧ LetsMove (prEvent "a" "h9" true false).pullRequest.pullRequest ∧
    (step held (prEvent "a" "h9" true false)).2.map (·.kind) =
      [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    (step held (prEvent "a" "h9" true false)).1.tasks.map (·.«at») = [3] ∧
    (step held (prEvent "a" "h9" true false)).1.movedAt = 300 := by
  decide +kernel

/-- Not Own: the same event at the same head, not task `a`'s own, changes nothing. -/
theorem covers_not_own :
    (prEvent "a" "h9" false false).pullRequest.own = false ∧ step held (prEvent "a" "h9" false false) = (held, []) := by
  decide +kernel

/-- Own, at row's Commit, while the tree lingers: PullRequest becomes p's and nothing more changes. -/
theorem covers_lingers :
    step { held with lingers := true } (prEvent "a" "h9" true false) =
      (recorded { held with lingers := true } (prEvent "a" "h9" true false).pullRequest, []) ∧
    (recorded held (prEvent "a" "h9" true false).pullRequest).pullRequest ≠ held.pullRequest := by
  decide +kernel

/-- Own, at another head, told, the pull request open: notice (pull-request-missing) to Owner, and task `a` stays. -/
theorem covers_missing :
    (prEvent "a" "h7" true true).pullRequest.pullRequest.state = PullRequestOpen ∧
    step held (prEvent "a" "h7" true true) =
      ({ recorded held (prEvent "a" "h7" true true).pullRequest with lastEffect := held.lastEffect + 1 },
        [missing held heldTask heldRow (prEvent "a" "h7" true true).pullRequest.pullRequest]) ∧
    (missing held heldTask heldRow (prEvent "a" "h7" true true).pullRequest.pullRequest).notice.to = "L-1/architect" := by
  decide +kernel

/-- Own, at another head, not told: PullRequest becomes p's and nothing more changes. -/
theorem covers_untold :
    step held (prEvent "a" "h7" true false) = (recorded held (prEvent "a" "h7" true false).pullRequest, []) := by
  decide +kernel

/-- Own, of a task in planning (not judged): PullRequest becomes p's and nothing more changes. -/
theorem covers_unjudged :
    ¬ Judged ((at_ 1).tasks.getD 0 default) (stepRow (at_ 1) ((at_ 1).tasks.getD 0 default)) ∧
    step (at_ 1) (prEvent "a" "h9" true true) = (recorded (at_ 1) (prEvent "a" "h9" true true).pullRequest, []) := by
  decide +kernel

/-- Own, naming no task of the state: PullRequest becomes p's and nothing more changes. -/
theorem covers_no_task :
    namedTask held (prEvent "z" "h9" true true).pullRequest = none ∧
    step held (prEvent "z" "h9" true true) = (recorded held (prEvent "z" "h9" true true).pullRequest, []) := by
  decide +kernel

end PullRequestRules

/-- info: 'Workflow.pull_request_event_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pull_request_event_rule
/-- info: 'Workflow.rule_determines' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rule_determines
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
/-- info: 'Workflow.PullRequestRules.stepRow_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms PullRequestRules.stepRow_kept
/-- info: 'Workflow.pull_request_moves_on_own_row' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pull_request_moves_on_own_row

end Workflow
