import Cores.Workflow.Step

/-!
# `Workflow.valid_report_advances`: what one report does to its issue

INFRA-6532 R9: "a valid passing report opens the next step's task, or ends the task at its last
step. A failed report returns the task to the step that v51 R7 names, or stops the task and opens a
notice to its owner. A retry of an applied report, a stale attempt, another author and an invalid
report change nothing (v51 R34)."

`ValidReportAdvances step` states that sentence as nine implications, each from a case of the state
and the report, read through the copy's own reading functions (doc.go's "Where a task stands"), to
what `step` does with `NewReport t r`:

1. A retry of an applied report with the same body: no effect, the state as it was (R34 "a retry
   after a lost reply cannot advance twice").
2. A changed retry, or a write the runner reports `key_reused`: the work unchanged, the key not
   spent, one refusal `HANDOFF_RETRY_CHANGED` (R34 "changed retry").
3. A stale attempt (another run of the issue): the work unchanged, the key spent, one refusal
   `HANDOFF_STALE_GENERATION` (R34 "a stale attempt").
4. Another author than the step's worker: the work unchanged, the key not spent, one refusal
   `HANDOFF_NOT_THE_STEPS_WORKER` (R34 "different author").
5. a. An entry the role's phase is not on, or above it: the work unchanged, one refusal.
   b. An entry behind the role's that does not answer for it: no task moves, and the current
   entry's task is owed to the claim again with its open, unless it is owed already; then the
   refusal `HANDOFF_STALE_ENTRY` (R11 "the current entry's task for a stale entry").
6. Every other refusal of doc.go's rules: the work unchanged, and one refusal, after the stop
   notice a late report of a stopped task gets (R34 "invalid report advances nothing").
7. A valid passing report: the task stands at its next place, and the next step's task is owed to
   that step's claim with its open, carrying the row the report completed (at an accepting place
   the run is kept and nothing is owed); or past its last place the task is done and nothing is
   owed. Either way the owner is told the step finished (phase-finished) (R9 "opens the next
   step's task, or ends the task at its last step").
8. A valid failed report: the task returns to the step v51 R7 names, its pass count rises, that
   step's task is owed, moved back, and the owner is told the step finished; or with no such step
   the task stops, every task still owed for it is withdrawn, and the owner is told with the stop's
   notice opened (R9 "returns the task to the step that v51 R7 names, or stops the task and opens
   a notice to its owner").

A report behind its role's entry that answers for it is valid (clause 7 covers it): one call
finishes a step. L15 (R12) is the two-call fence that refused it; `Faults/L15.lean` puts it back
and refutes this statement.

C4: the workflow core has no `Limits`. Its step reads none; the composed step computes each
deadline from the `Bound` an `open` names. The statement mentions no `Limits`, so it holds for every
`Limits` of the composed step.

No clause needs a shape of the state: each outcome is stated with the copy's own arithmetic
(`Int64` places and entries, which wrap as Go's do), so the theorem holds for every state.

A fail at testing or at a step that names a `returnTo` below 0 is outside clause 8: the route
refuses it (`api.returnToRefusal`, `INVALID_RETURN_TO`), and Go's `returnWork` would enter the place
it names, where `t.Line[t.At-1]` panics.
-/

namespace Workflow

/-! ## Where a report stands -/

namespace Case

/-- The index of the task `r` names, as `taskIndex` answers it. -/
abbrev index (s : State) (r : Report) : Nat := (taskIndex s.tasks r.task).1

/-- `T`, the task `r` names (the zero task where none has its id). -/
abbrev task (s : State) (r : Report) : Task := s.tasks.getD (index s r) default

/-- `phase(T)`. -/
abbrev stands (s : State) (r : Report) : Phase := standing (task s r)

/-- `rolePlace(T, r.role)`. -/
abbrev place (s : State) (r : Report) : Int64 := rolePlace (task s r) r.role

/-- `row`: the role's row at its place, the zero row there where none is kept. -/
abbrev row (s : State) (r : Report) : Row := rowAt s.rows (task s r).id (place s r) r.role

/-- `entry`: the role's run of the highest entry at its place, the zero run where none is. -/
abbrev entry (s : State) (r : Report) : Run := (entryRun s.runs (task s r).id (place s r) r.role).1

/-- The step's worker (doc.go rule 7): `entry`'s claim, or where no run is, the line step's. -/
def worker (s : State) (r : Report) : String :=
  if (stepAt (task s r) (place s r)).2 && !(entryRun s.runs (task s r).id (place s r) r.role).2 then
    (stepAt (task s r) (place s r)).1.claim
  else (entry s r).claim

/-- `reported`: the phase of `r`'s own run (doc.go rule 9). -/
abbrev reported (s : State) (r : Report) : Phase := reportedPhase s r (stands s r)

end Case

/-! ## The cases -/

section Cases

variable (s : State) (r : Report)

/-- Clause 1: `r.key` is applied with `r`'s body. -/
def AppliedSame : Prop :=
  (appliedOf s.applied r.key).2 = true ∧ (appliedOf s.applied r.key).1.report = r.body

/-- Clause 2: `r.key` is applied with another body, or the runner reports the key reused. -/
def ChangedRetry : Prop :=
  (appliedOf s.applied r.key).2 = true ∧ (appliedOf s.applied r.key).1.report ≠ r.body ∨
  (appliedOf s.applied r.key).2 = false ∧ r.write = WriteKeyReused

/-- A key not applied, whose handoff record the runner wrote or needed none. -/
def Fresh : Prop :=
  (appliedOf s.applied r.key).2 = false ∧ r.write ≠ WriteKeyReused ∧ r.write ≠ WriteFailed

/-- Clause 3: another run of the issue. -/
def StaleAttempt : Prop :=
  Fresh s r ∧ (r.serving ≠ s.generation ∨ r.generation ≠ s.generation)

/-- Past rules 1 to 6: a phase worker's report, of this run, of a task of the plan not passed. -/
def OfTask : Prop :=
  Fresh s r ∧ r.serving = s.generation ∧ r.generation = s.generation ∧ r.role ≠ Architect ∧
  (taskIndex s.tasks r.task).2 = true ∧ (Case.task s r).state ≠ TaskPassed

/-- Clause 4. -/
def AnotherAuthor : Prop :=
  OfTask s r ∧ Case.worker s r ≠ "" ∧ r.claim ≠ "" ∧ r.claim ≠ Case.worker s r

/-- Past rule 7. -/
def OfTheWorker : Prop :=
  OfTask s r ∧ (Case.worker s r = "" ∨ r.claim = "" ∨ r.claim = Case.worker s r)

/-- Rule 8: `r` and the role's phase are both on an entry, and not the same one. -/
def EntryDiffers : Prop :=
  OfTheWorker s r ∧ r.entry ≠ 0 ∧ (Case.entry s r).entry ≠ 0 ∧ r.entry ≠ (Case.entry s r).entry

/-- Clause 5a: the role does not run the phase `T` stands at, or `r`'s entry is above its own. -/
def StaleEntryAhead : Prop :=
  EntryDiffers s r ∧ (runsAt s.tasks (Case.stands s r) r.role = false ∨ r.entry > (Case.entry s r).entry)

/--
A report behind its role's entry answers for that entry when the phase ends with a handoff record,
no move back raised the entry, and `r` is at the head the record holds (`behindClause` is "").
-/
def Answers : Prop :=
  (handoffOf (Case.stands s r)).1 ≠ "" ∧ (Case.entry s r).movedBack = false ∧ r.commit ≠ "" ∧
  r.commit = s.pullRequest.head

/-- Clause 5b. -/
def StaleEntryBehind : Prop :=
  EntryDiffers s r ∧ runsAt s.tasks (Case.stands s r) r.role = true ∧ ¬ r.entry > (Case.entry s r).entry ∧
  ¬ Answers s r

/-- Past rule 8. -/
def Judged : Prop :=
  OfTheWorker s r ∧ ¬ StaleEntryAhead s r ∧ ¬ StaleEntryBehind s r

/-- `current` (doc.go rule 9): `r` is of the phase `T` stands at. -/
def Current : Prop :=
  Case.reported s r = Case.stands s r ∧ (Case.stands s r ≠ StepPhase ∨ runsAt s.tasks StepPhase r.role = true)

/-- `r` left its phase (doc.go rule 10). -/
def Left : Prop :=
  leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true

/-- `r` is late: of `T`'s stopped step, which its claim ran and did not report (doc.go rule 10). -/
def Late : Prop :=
  ¬ Current s r ∧ ¬ Left s r ∧ (Case.task s r).state = TaskStopped ∧ stoodAt (Case.task s r) = Case.reported s r ∧
  stepOfRole (Case.task s r) r.role = (Case.task s r).«at» ∧ isStepPlace (Case.task s r) (Case.task s r).«at» = true ∧
  ranUnreported (Case.row s r) (Case.entry s r) r.claim = true

instance : Decidable (Current s r) := by unfold Current; infer_instance

/-- The place a fail's `returnTo` is judged from (doc.go rule 13). -/
def site : Int64 :=
  if Current s r then (Case.task s r).«at» else stepOfRole (Case.task s r) r.role

/-- `r` names a `returnTo` that is no earlier step (doc.go rule 13). -/
def ReturnRefused : Prop :=
  r.returnTo > 0 ∧ returnRefusal s.issue (Case.task s r) (site s r) (Case.reported s r) r.returnTo ≠ ""

/-- `r` names failed tasks where none are attested (doc.go rule 14). -/
def FailedTasksUnexpected : Prop :=
  r.failedTasks ≠ [] ∧ ¬ (Current s r ∧ s.attests = true ∧ isStepPlace (Case.task s r) (Case.task s r).«at» = true)

/-- The phase `r` reports ends with a handoff record that `r.role` writes. -/
def Takes : Prop :=
  (handoffOf (Case.reported s r)).1 ≠ "" ∧ (handoffOf (Case.reported s r)).2 = r.role

instance : Decidable (Takes s r) := by unfold Takes; infer_instance

/-- A report body missing or unexpected (doc.go rule 15). -/
def BodyMismatch : Prop :=
  Takes s r ∧ r.body = "" ∨ ¬ Takes s r ∧ r.body ≠ ""

/-- `r` ends the retro. -/
def EndsRetro : Prop :=
  Current s r ∧ Case.stands s r = Retro

instance : Decidable (EndsRetro s r) := by unfold EndsRetro; infer_instance

/-- A rating missing or unexpected (doc.go rule 16). -/
def RatingMismatch : Prop :=
  EndsRetro s r ∧ r.rating = 0 ∧ r.mustRate = true ∨ ¬ EndsRetro s r ∧ r.rating ≠ 0

/-- One of doc.go's rules 10 to 16 refuses `r`. -/
def RefusedLater : Prop :=
  ¬ Current s r ∧ ¬ Left s r ∧ ¬ Late s r ∨ s.lingers = true ∨ Late s r ∨ ReturnRefused s r ∨
  FailedTasksUnexpected s r ∨ BodyMismatch s r ∨ RatingMismatch s r

/--
Clause 6: a failed write, the architect, no such task, a passed task, or past rule 8 one of rules
10 to 16.
-/
def Invalid : Prop :=
  (appliedOf s.applied r.key).2 = false ∧ r.write ≠ WriteKeyReused ∧ r.write = WriteFailed ∨
  Fresh s r ∧ r.serving = s.generation ∧ r.generation = s.generation ∧
    (r.role = Architect ∨ (taskIndex s.tasks r.task).2 = false ∨ (Case.task s r).state = TaskPassed) ∨
  Judged s r ∧ RefusedLater s r

/--
Clauses 7 and 8: none of clauses 1 to 6 holds, and `r` is of the phase `T` stands at. A report
behind its role's entry that answers for it is valid.
-/
def Valid : Prop :=
  ¬ AppliedSame s r ∧ ¬ ChangedRetry s r ∧ ¬ StaleAttempt s r ∧ ¬ AnotherAuthor s r ∧
  ¬ StaleEntryAhead s r ∧ ¬ StaleEntryBehind s r ∧ ¬ Invalid s r ∧ Current s r

/-- Clause 7: the report passes its phase. -/
def Passing : Prop :=
  Case.stands s r = Planning ∨ Case.stands s r = Retro ∨
  Case.stands s r = Implementing ∧
    (s.pullRequest.state = PullRequestOpen ∨ s.pullRequest.state = PullRequestMerged) ∧
    ¬ (r.gitHubUnread = true ∧ s.pullRequest.state = PullRequestOpen ∧ s.pullRequest.head ≠ r.commit) ∨
  (Case.stands s r = Testing ∨ Case.stands s r = StepPhase) ∧ r.verdict = VerdictPass ∨
  Case.stands s r = Reviewing ∧ (Case.row s r).decision = DecisionApproved ∧
    (Case.row s r).decisionHead = s.pullRequest.head

/-- Clause 8: the report fails its phase. -/
def Failed : Prop :=
  (Case.stands s r = Testing ∨ Case.stands s r = StepPhase) ∧ r.verdict = VerdictFail ∧ 0 ≤ r.returnTo ∨
  Case.stands s r = Reviewing ∧ (Case.row s r).decision = DecisionChangesRequested

instance : Decidable (AppliedSame s r) := by unfold AppliedSame; infer_instance
instance : Decidable (ChangedRetry s r) := by unfold ChangedRetry; infer_instance
instance : Decidable (Fresh s r) := by unfold Fresh; infer_instance
instance : Decidable (StaleAttempt s r) := by unfold StaleAttempt; infer_instance
instance : Decidable (OfTask s r) := by unfold OfTask; infer_instance
instance : Decidable (AnotherAuthor s r) := by unfold AnotherAuthor; infer_instance
instance : Decidable (OfTheWorker s r) := by unfold OfTheWorker; infer_instance
instance : Decidable (EntryDiffers s r) := by unfold EntryDiffers; infer_instance
instance : Decidable (StaleEntryAhead s r) := by unfold StaleEntryAhead; infer_instance
instance : Decidable (Answers s r) := by unfold Answers; infer_instance
instance : Decidable (StaleEntryBehind s r) := by unfold StaleEntryBehind; infer_instance
instance : Decidable (Judged s r) := by unfold Judged; infer_instance
instance : Decidable (Left s r) := by unfold Left; infer_instance
instance : Decidable (Late s r) := by unfold Late; infer_instance
instance : Decidable (ReturnRefused s r) := by unfold ReturnRefused; infer_instance
instance : Decidable (FailedTasksUnexpected s r) := by unfold FailedTasksUnexpected; infer_instance
instance : Decidable (BodyMismatch s r) := by unfold BodyMismatch; infer_instance
instance : Decidable (RatingMismatch s r) := by unfold RatingMismatch; infer_instance
instance : Decidable (RefusedLater s r) := by unfold RefusedLater; infer_instance
instance : Decidable (Invalid s r) := by unfold Invalid; infer_instance
instance : Decidable (Valid s r) := by unfold Valid; infer_instance
instance : Decidable (Passing s r) := by unfold Passing; infer_instance
instance : Decidable (Failed s r) := by unfold Failed; infer_instance

/--
Clause 8's target: the `returnTo` a testing or step fail names, else the first step place before
`T`'s whose step implements (`returnTarget`), 0 where there is none.
-/
def target : Int64 :=
  if (Case.stands s r = Testing ∨ Case.stands s r = StepPhase) ∧ r.returnTo > 0 then r.returnTo
  else returnTarget (Case.task s r)

end Cases

/-! ## The outcomes -/

/--
The work of the issue as it was. `applied` may gain the report's key, so that a spent refusal makes
the same report again already recorded, and `lastEffect` counts the refusal's id.
-/
def Unchanged (s s' : State) : Prop :=
  s'.tasks = s.tasks ∧ s'.runs = s.runs ∧ s'.rows = s.rows ∧ s'.owed = s.owed ∧
  s'.mergerOwed = s.mergerOwed ∧ s'.movedAt = s.movedAt

def OnlyRefusal (effs : List Effect) : Prop :=
  ∃ f, effs = [f] ∧ f.kind = EffectRefuse

/-- `OnlyRefusal`, with the refusal's code. -/
def Refuses (code : String) (effs : List Effect) : Prop :=
  ∃ f, effs = [f] ∧ f.kind = EffectRefuse ∧ f.refuse.code = code

/-- The stop notice a late report of a stopped task gets. -/
def LateStop (s : State) (f : Effect) : Prop :=
  f.kind = EffectStop ∧ f.notice.kind = NoticeLateReport ∧ f.notice.to = s.owner

/-- Clause 6's effects: one refusal, after the late report's stop where there is one. -/
def RefusedOnly (s : State) (effs : List Effect) : Prop :=
  ∃ f, f.kind = EffectRefuse ∧ (effs = [f] ∨ ∃ g, LateStop s g ∧ effs = [g, f])

/-- The effect `id` that owes `o` as `kind`, and the open of its wait, whose episode is `id`. -/
def owedEffects (s : State) (kind : EffectKind) (id : Core.EffectID) (o : Owe) : List Effect :=
  [{ (default : Effect) with id, kind, owe := o },
   { (default : Effect) with
     id := id + 1, kind := EffectOpen,
     «open» := { kind := ObligationStep, subject := subjectOf s.issue o.task o.place o.role o.entry,
                 episode := id, owner := s.owner, workLimit := Core.DeliverBound, «until» := 0 } }]

/-- The stop of task `T` the effect `id` tells the owner, and the open of its notice. -/
def stopEffects (s : State) (id : Core.EffectID) (T : Task) (why : String) : List Effect :=
  [{ (default : Effect) with
     id, kind := EffectStop,
     notice := { (default : Notice) with
       to := s.owner, kind := NoticeTaskStopped, task := T.id, place := T.«at»,
       why := stoppedSentence s.issue T.id why } },
   { (default : Effect) with
     id := id + 1, kind := EffectOpen,
     «open» := { kind := ObligationNotice, subject := s.issue ++ "/" ++ T.id, episode := id,
                 owner := s.owner, workLimit := Core.NoticeBound, «until» := 0 } }]

/-- The row `r` completes at `t` (doc.go rule 17). -/
def completedRow (s : State) (t : Core.Time) (r : Report) : Row :=
  let row := { Case.row s r with
    claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary, record := r.record,
    version := r.version, report := r.body, session := r.session, completed := t, failedTasks := r.failedTasks }
  if EndsRetro s r then { row with rating := r.rating, reason := r.reason } else row

/-- The report the next task carries: the completed row, with its handoff word where `r.role` writes it. -/
def carried (s : State) (t : Core.Time) (r : Report) : Handoff :=
  let row := completedRow s t r
  { word := if Takes s r then (handoffOf (Case.reported s r)).1 else "", version := row.version,
    role := row.role, session := row.session, head := row.commit, verdict := row.verdict,
    summary := row.summary, body := row.report }

/-- Clause 5b's outcome. -/
def BehindOutcome (s : State) (r : Report) (s' : State) (effs : List Effect) : Prop :=
  let e := Case.entry s r
  s'.tasks = s.tasks ∧ s'.runs = s.runs ∧ s'.rows = s.rows ∧ s'.movedAt = s.movedAt ∧
  s'.mergerOwed = s.mergerOwed ∧ s'.applied = s.applied ∧
  (owes s.owed r.claim e = true → s'.owed = s.owed ∧ Refuses "HANDOFF_STALE_ENTRY" effs) ∧
  (owes s.owed r.claim e = false →
    s'.owed = s.owed ++ [{ effect := s.lastEffect + 1, claim := r.claim, task := e.task, place := e.place,
                           role := e.role, entry := e.entry }] ∧
    ∃ f, effs = owedEffects s EffectOweEntry (s.lastEffect + 1)
        { claim := r.claim, role := e.role, task := e.task, place := e.place,
          phase := (stepAt (Case.task s r) e.place).1.phase, entry := e.entry, movedBack := e.movedBack,
          report := default } ++ [f] ∧
      f.kind = EffectRefuse ∧ f.refuse.code = "HANDOFF_STALE_ENTRY")

/-- The phase-finished notice to the owner: `T`'s step left its phase, with `r`'s summary and verdict. -/
def ended (s : State) (r : Report) : Notice :=
  let T := Case.task s r
  { (default : Notice) with
    to := s.owner, kind := NoticePhaseFinished, task := T.id, place := T.«at»,
    role := (stepAt T T.«at»).1.role, phase := Case.stands s r, summary := r.summary, verdict := r.verdict }

/-- The effect `id` that sends `ended`. -/
def endedEffect (s : State) (r : Report) (id : Core.EffectID) : Effect :=
  { (default : Effect) with id, kind := EffectNotice, notice := ended s r }

/--
`T` enters place `n` and the owner is told its step finished. Entering a step place clears the row
the place's role holds there, so the completed row stays only at another place or role. An
accepting place keeps a run with no entry and owes no task.
-/
def Enters (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) (n : Int64)
    (movedBack : Bool) : Prop :=
  let T := Case.task s r
  let next := (stepAt T n).1
  (next.phase ≠ Accepting →
    (Case.place s r ≠ n ∨ r.role ≠ next.role → completedRow s t r ∈ s'.rows) ∧
    ∃ pre id, (∀ f ∈ pre, f.kind = EffectClose ∨ f.kind = EffectMoot) ∧ s'.lastEffect = id + 1 + 1 ∧
      effs = pre ++ owedEffects s EffectOweTask id
        { claim := next.claim, role := next.role, task := T.id, place := n, phase := next.phase,
          entry := highestEntry s.runs next.role + 1, movedBack, report := carried s t r } ++
        [endedEffect s r (id + 1 + 1)]) ∧
  (next.phase = Accepting →
    completedRow s t r ∈ s'.rows ∧
    { task := T.id, place := n, role := next.role, claim := next.claim, entry := 0, movedBack := false,
      given := false } ∈ s'.runs ∧
    ∃ pre, (∀ f ∈ pre, f.kind = EffectClose) ∧ effs = pre ++ [endedEffect s r s'.lastEffect])

/-- Clause 7's outcome. -/
def Advances (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) : Prop :=
  let T := Case.task s r
  let n := T.«at» + 1
  (n > Int64.ofNat T.line.length →
    s'.tasks = s.tasks.set (Case.index s r) { T with state := TaskDone } ∧
    completedRow s t r ∈ s'.rows ∧
    ∃ pre, (∀ f ∈ pre, f.kind = EffectClose) ∧ effs = pre ++ [endedEffect s r s'.lastEffect]) ∧
  (¬ n > Int64.ofNat T.line.length →
    s'.tasks = s.tasks.set (Case.index s r) { T with «at» := n } ∧ Enters s t r s' effs n false)

/-- Clause 8's outcome. -/
def Returns (s : State) (t : Core.Time) (r : Report) (s' : State) (effs : List Effect) : Prop :=
  let T := Case.task s r
  let n := target s r
  (n ≠ 0 →
    s'.tasks = s.tasks.set (Case.index s r) { T with «at» := n, pass := T.pass + 1 } ∧
    Enters s t r s' effs n true) ∧
  (n = 0 →
    let why := unreturnedReason T.«at» (stepAt T T.«at»).1.role
    s'.tasks = s.tasks.set (Case.index s r) { T with state := TaskStopped, stoppedReason := why } ∧
    completedRow s t r ∈ s'.rows ∧
    s'.owed = s.owed.filter (fun o => o.task != T.id) ∧
    ∃ pre id, (∀ f ∈ pre, f.kind = EffectClose ∨ f.kind = EffectMoot ∧ f.moot.by_ = MootTaskStopped) ∧
      (∀ o ∈ s.owed, o.task = T.id →
        ∃ f ∈ pre, f.kind = EffectClose ∧ f.close.episode = o.effect ∨
          f.kind = EffectMoot ∧ f.moot.episode = o.effect) ∧
      s'.lastEffect = id + 1 ∧ effs = pre ++ stopEffects s id T why)

/-! ## The statement -/

/-- INFRA-6532 R9 over a step function: clauses 1 to 8 of this module's documentation. -/
def ValidReportAdvances (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (r : Report),
    let s' := (stepFn s (NewReport t r)).1
    let effs := (stepFn s (NewReport t r)).2
    (AppliedSame s r → stepFn s (NewReport t r) = (s, [])) ∧
    (ChangedRetry s r → Unchanged s s' ∧ s'.applied = s.applied ∧ Refuses "HANDOFF_RETRY_CHANGED" effs) ∧
    (StaleAttempt s r → Unchanged s s' ∧
      s'.applied = putApplied s.applied { key := r.key, report := r.body } ∧
      Refuses "HANDOFF_STALE_GENERATION" effs) ∧
    (AnotherAuthor s r → Unchanged s s' ∧ s'.applied = s.applied ∧
      Refuses "HANDOFF_NOT_THE_STEPS_WORKER" effs) ∧
    (StaleEntryAhead s r → Unchanged s s' ∧ s'.applied = s.applied ∧ OnlyRefusal effs) ∧
    (StaleEntryBehind s r → BehindOutcome s r s' effs) ∧
    (Invalid s r → Unchanged s s' ∧ RefusedOnly s effs) ∧
    (Valid s r → Passing s r → Advances s t r s' effs) ∧
    (Valid s r → Failed s r → Returns s t r s' effs)

/-! ## Coverage: each clause's case holds of some state and report -/

namespace Witness

def line : List LineStep :=
  [ { phase := Planning, role := Planner, claim := "p", implements := false },
    { phase := Implementing, role := Implementer, claim := "i", implements := true },
    { phase := Testing, role := Tester, claim := "t", implements := false },
    { phase := Reviewing, role := Reviewer, claim := "v", implements := false },
    { phase := Retro, role := Implementer, claim := "i", implements := false },
    { phase := Merging, role := Merger, claim := "m", implements := false } ]

def run (place : Int64) (role claim : String) (entry : Int64) : Run :=
  { task := "a", place, role, claim, entry, movedBack := false, given := true }

def runs : List Run :=
  [run 1 Planner "p" 1, run 2 Implementer "i" 1, run 3 Tester "t" 1, run 4 Reviewer "v" 1,
   run 5 Implementer "i" 2, run 6 Merger "m" 1]

/-- Task `a` running at `place`, each step before it and its own entered once. -/
def at_ (place : Int64) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { state := PullRequestOpen, head := "h2" },
    tasks := [{ id := "a", line, «at» := place, state := TaskRunning, stoppedReason := "", pass := 0 }],
    runs := runs.take place.toNatClampNeg }

/-- The report of `role`'s claim at entry `entry`, its handoff record written where it writes one. -/
def by_ (role claim : String) (entry : Int64) (body : String) : Report :=
  { (default : Report) with
    key := role ++ "-" ++ toString entry, claim, role, task := "a", generation := 3, serving := 3, entry,
    commit := "h2", body, write := if body = "" then WriteNone else WriteWritten, record := "rec",
    version := 1, session := "s" }

def planner : Report := by_ Planner "p" 1 "{}"
def implementer : Report := by_ Implementer "i" 1 "{}"
def tester (verdict : String) : Report := { by_ Tester "t" 1 "{}" with verdict }
def reviewer : Report := by_ Reviewer "v" 1 "{}"
def retro : Report := by_ Implementer "i" 2 ""

/-- At reviewing, the reviewer's row holding `decision` at head `h2`. -/
def reviewing (decision : String) : State :=
  { at_ 4 with rows := [{ (default : Row) with task := "a", place := 4, role := Reviewer, decision, decisionHead := "h2" }] }

/-- At testing, the tester's phase entered again (entry 2) by a move that did not move it back. -/
def reentered : State :=
  { at_ 3 with runs := (at_ 3).runs ++ [run 3 Tester "t" 2] }

/-- A task whose first step, an auditor's step, has no implementing step before it. -/
def auditing : State :=
  { at_ 1 with
    tasks := [{ id := "b", «at» := 1, state := TaskRunning, stoppedReason := "", pass := 0,
                line := [ { phase := StepPhase, role := "auditor", claim := "x", implements := false },
                          { phase := Implementing, role := Implementer, claim := "i", implements := true } ] }],
    runs := [{ task := "b", place := 1, role := "auditor", claim := "x", entry := 1, movedBack := false, given := true }] }

def auditor (verdict : String) : Report :=
  { (default : Report) with
    key := "x-" ++ verdict, claim := "x", role := "auditor", task := "b", generation := 3, serving := 3,
    entry := 1, commit := "h2", verdict }

/-- Task `c` at testing, its last step, or before the owner's acceptance where `accepts`. -/
def lastTest (accepts : Bool) : State :=
  { at_ 1 with
    tasks := [{ id := "c", «at» := 2, state := TaskRunning, stoppedReason := "", pass := 0,
                line := [ { phase := Implementing, role := Implementer, claim := "i", implements := true },
                          { phase := Testing, role := Tester, claim := "t", implements := false } ] ++
                  if accepts then [{ phase := Accepting, role := Architect, claim := "o", implements := false }]
                  else [] }],
    runs := [{ run 1 Implementer "i" 1 with task := "c" }, { run 2 Tester "t" 1 with task := "c" }] }

def lastTester : Report := { tester VerdictPass with task := "c" }

end Witness

open Witness in
theorem valid_report_advances_coverage_1 :
    AppliedSame { at_ 1 with applied := [{ key := planner.key, report := planner.body }] } planner := by
  decide

open Witness in
theorem valid_report_advances_coverage_2 :
    ChangedRetry { at_ 1 with applied := [{ key := planner.key, report := "{\"other\":1}" }] } planner ∧
    ChangedRetry (at_ 1) { planner with write := WriteKeyReused } := by
  decide

open Witness in
theorem valid_report_advances_coverage_3 :
    StaleAttempt (at_ 1) { planner with serving := 2 } ∧ StaleAttempt (at_ 1) { planner with generation := 4 } := by
  decide

open Witness in
theorem valid_report_advances_coverage_4 : AnotherAuthor (at_ 1) { planner with claim := "q" } := by
  decide

open Witness in
theorem valid_report_advances_coverage_5a :
    StaleEntryAhead reentered { tester VerdictPass with entry := 3 } ∧
    StaleEntryAhead { reentered with tasks := (at_ 4).tasks } (tester VerdictPass) := by
  decide

open Witness in
theorem valid_report_advances_coverage_5b :
    StaleEntryBehind reentered { tester VerdictPass with commit := "h1" } ∧
    StaleEntryBehind
      { reentered with owed := [{ effect := 9, claim := "t", task := "a", place := 3, role := Tester, entry := 2 }] }
      { tester VerdictPass with commit := "h1" } := by
  decide

open Witness in
theorem valid_report_advances_coverage_6 :
    Invalid (at_ 1) { planner with write := WriteFailed } ∧
    Invalid (at_ 1) { planner with role := Architect } ∧
    Invalid (at_ 1) { planner with task := "z" } ∧
    Invalid { at_ 1 with tasks := (at_ 1).tasks.map ({ · with state := TaskPassed }) } planner ∧
    Invalid { at_ 3 with rows := [{ (default : Row) with task := "a", place := 1, role := Planner, completed := 50 }] }
      planner ∧
    Invalid { at_ 1 with lingers := true } planner ∧
    Invalid { at_ 3 with tasks := (at_ 3).tasks.map ({ · with state := TaskStopped }) } (tester VerdictFail) ∧
    Invalid (at_ 3) { tester VerdictFail with returnTo := 3 } ∧
    Invalid (at_ 1) { planner with failedTasks := ["b"] } ∧
    Invalid (at_ 1) { planner with body := "" } ∧
    Invalid (at_ 5) { retro with body := "{}" } ∧
    Invalid (at_ 5) { retro with mustRate := true } ∧
    Invalid (at_ 1) { planner with rating := 3 } := by
  decide

open Witness in
theorem valid_report_advances_coverage_7 :
    (Valid (at_ 1) planner ∧ Passing (at_ 1) planner) ∧
    (Valid (at_ 2) implementer ∧ Passing (at_ 2) implementer) ∧
    (Valid (at_ 3) (tester VerdictPass) ∧ Passing (at_ 3) (tester VerdictPass)) ∧
    (Valid (reviewing DecisionApproved) reviewer ∧ Passing (reviewing DecisionApproved) reviewer) ∧
    (Valid (at_ 5) retro ∧ Passing (at_ 5) retro) ∧
    (Valid auditing (auditor VerdictPass) ∧ Passing auditing (auditor VerdictPass)) ∧
    (Valid reentered (tester VerdictPass) ∧ Passing reentered (tester VerdictPass)) ∧
    (Valid (lastTest false) lastTester ∧ Passing (lastTest false) lastTester ∧
      (Case.task (lastTest false) lastTester).«at» + 1 >
        Int64.ofNat (Case.task (lastTest false) lastTester).line.length) ∧
    (Valid (lastTest true) lastTester ∧ Passing (lastTest true) lastTester ∧
      (stepAt (Case.task (lastTest true) lastTester) 3).1.phase = Accepting) := by
  decide

open Witness in
theorem valid_report_advances_coverage_8 :
    (Valid (at_ 3) (tester VerdictFail) ∧ Failed (at_ 3) (tester VerdictFail)) ∧
    (Valid (at_ 3) { tester VerdictFail with returnTo := 1 } ∧ Failed (at_ 3) { tester VerdictFail with returnTo := 1 }) ∧
    (Valid (reviewing DecisionChangesRequested) reviewer ∧
      Failed (reviewing DecisionChangesRequested) reviewer) ∧
    (Valid auditing (auditor VerdictFail) ∧ Failed auditing (auditor VerdictFail) ∧
      target auditing (auditor VerdictFail) = 0) := by
  decide

/-! ## The proof

`report` is one `Id.run do` block. A proof unfolds it once with `simp only`, giving it the facts of
its case in the Bool forms the copy tests, so `simp` keeps one side of each branch. The branches of
rules 7, 8 and 13 that a valid report passes go on to the same step on either side, so
`ite_worker`, `ite_entry` and `ite_return` fold them before the step is read further.
-/

-- One list of `simp` facts unfolds `report` along every path of a case; each path uses part of it.
set_option linter.unusedSimpArgs false

/-! ### The step's sorted lists -/

theorem binarySearchFunc_found [Inhabited α] {x : List α} {v : α} {cmp : α → α → Ordering}
    (h : (binarySearchFunc x v cmp).2 = true) :
    (binarySearchFunc x v cmp).1 < x.length ∧ cmp (x.getD (binarySearchFunc x v cmp).1 default) v = .eq := by
  revert h
  unfold binarySearchFunc
  simp only [Id.run_bind, Id.run_pure, Bool.and_eq_true, decide_eq_true_eq, beq_iff_eq, imp_self]

theorem mem_put_self [Inhabited α] (l : List α) (v : α) (cmp : α → α → Ordering) : v ∈ put l v cmp := by
  have hf := @binarySearchFunc_found _ _ l v cmp
  unfold put
  rcases hb : binarySearchFunc l v cmp with ⟨i, found⟩
  rw [hb] at hf
  cases found
  · simp
  · simp only [forall_const] at hf
    simp [List.mem_set hf.1]

theorem mem_put_of_mem [Inhabited α] {l : List α} {v y : α} {cmp : α → α → Ordering} (hy : y ∈ l)
    (hne : cmp y v ≠ .eq) : y ∈ put l v cmp := by
  have hf := @binarySearchFunc_found _ _ l v cmp
  unfold put
  rcases hb : binarySearchFunc l v cmp with ⟨i, found⟩
  rw [hb] at hf
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.mem_append, List.mem_cons]
    rw [← List.take_append_drop i l, List.mem_append] at hy
    rcases hy with h | h
    · exact Or.inl h
    · exact Or.inr (Or.inr h)
  · simp only [forall_const] at hf
    simp only [↓reduceIte]
    obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.mp hy
    have hij : i ≠ j := by
      rintro rfl
      apply hne
      simpa [List.getD_eq_getElem?_getD, hj] using hf.2
    exact List.mem_iff_getElem.mpr ⟨j, by simpa using hj, by simp [hij]⟩

theorem rowOrder_eq {x y : Row}
    (h : ((compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role)) = .eq) :
    x.task = y.task ∧ x.place = y.place ∧ x.role = y.role := by
  simp only [Ordering.then_eq_eq] at h
  exact ⟨Std.LawfulEqOrd.eq_of_compare h.1, Std.LawfulEqOrd.eq_of_compare h.2.1,
    Std.LawfulEqOrd.eq_of_compare h.2.2⟩

theorem mem_putRow_self (rows : List Row) (row : Row) : row ∈ putRow rows row := mem_put_self _ _ _

/-- A row of another task, place or role than the one put stays, sorted or not. -/
theorem mem_putRow_of_mem {rows : List Row} {row y : Row} (hy : y ∈ rows)
    (hne : ¬ (y.task = row.task ∧ y.place = row.place ∧ y.role = row.role)) : y ∈ putRow rows row :=
  mem_put_of_mem hy fun h => hne (rowOrder_eq h)

theorem mem_putRun_self (runs : List Run) (run : Run) : run ∈ putRun runs run := mem_put_self _ _ _

/-! ### Loops -/

theorem forIn_yield_induct {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : List α → β → Prop) (h0 : P [] init)
    (hs : ∀ done a b, P done b → ∃ b', f a b = ForInStep.yield b' ∧ P (done ++ [a]) b') :
    P l (forIn l init f) := by
  suffices ∀ (l done : List α) (b : β), P done b → P (done ++ l) (forIn l b f) by
    simpa using this l [] init h0
  intro l
  induction l with
  | nil => intro done b h; simp only [List.append_nil]; exact h
  | cons a l ih =>
    intro done b h
    obtain ⟨b', hf, hP⟩ := hs done a b h
    rw [List.forIn_cons, hf]
    have := ih (done ++ [a]) b' hP
    rw [List.append_assoc, List.singleton_append] at this
    exact this

/-- The effects one pass over owed tasks emits after the id `last`, one per task, ids counting up. -/
def emitted (mk : Owed → Effect) : Core.EffectID → List Owed → List Effect
  | _, [] => []
  | last, o :: os => { mk o with id := last + 1 } :: emitted mk (last + 1) os

def lastAfter : Core.EffectID → List Owed → Core.EffectID
  | last, [] => last
  | last, _ :: os => lastAfter (last + 1) os

theorem emitted_append (mk : Owed → Effect) :
    ∀ (last : Core.EffectID) (l : List Owed) (a : Owed),
      emitted mk last (l ++ [a]) = emitted mk last l ++ [{ mk a with id := lastAfter last l + 1 }] ∧
      lastAfter last (l ++ [a]) = lastAfter last l + 1
  | _, [], _ => ⟨rfl, rfl⟩
  | last, o :: os, a => by
    obtain ⟨h1, h2⟩ := emitted_append mk (last + 1) os a
    exact ⟨by simp [emitted, lastAfter, h1], by simp [lastAfter, h2]⟩

theorem mem_emitted {mk : Owed → Effect} :
    ∀ {last : Core.EffectID} {l : List Owed} {f : Effect}, f ∈ emitted mk last l →
      ∃ o ∈ l, f = { mk o with id := f.id }
  | _, [], _, h => by simp [emitted] at h
  | last, o :: os, f, h => by
    simp only [emitted, List.mem_cons] at h
    rcases h with rfl | h
    · exact ⟨o, by simp, rfl⟩
    · obtain ⟨o', ho', hf⟩ := mem_emitted h
      exact ⟨o', List.mem_cons_of_mem _ ho', hf⟩

theorem emitted_mem {mk : Owed → Effect} :
    ∀ {last : Core.EffectID} {l : List Owed} {o : Owed}, o ∈ l →
      ∃ f ∈ emitted mk last l, f = { mk o with id := f.id }
  | _, [], _, h => by simp at h
  | last, o' :: os, o, h => by
    simp only [List.mem_cons] at h
    rcases h with rfl | h
    · exact ⟨{ mk o with id := last + 1 }, by simp [emitted], rfl⟩
    · obtain ⟨f, hf, he⟩ := emitted_mem (mk := mk) (last := last + 1) h
      exact ⟨f, by simp only [emitted, List.mem_cons]; exact Or.inr hf, he⟩

/-- The close `closeOwed` emits for the owed task `o`, but for its id. -/
def closeOf (issue outcome : String) (o : Owed) : Effect :=
  { (default : Effect) with
    kind := EffectClose,
    close := { kind := ObligationStep, subject := subjectOf issue o.task o.place o.role o.entry, episode := o.effect,
               outcome } }

/-- The moot `mootOwed` emits for the owed task `o`, but for its id. -/
def mootOf (issue by_ : String) (o : Owed) : Effect :=
  { (default : Effect) with
    kind := EffectMoot,
    moot := { kind := ObligationStep, subject := subjectOf issue o.task o.place o.role o.entry, episode := o.effect,
              by_ } }

theorem closeOwed_eq (st : Stepping) (m : Owed → Bool) (outcome : String) :
    closeOwed st m outcome =
      { s := { st.s with owed := st.s.owed.filter (fun o => !m o),
                         lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
        effects := st.effects ++ emitted (closeOf st.s.issue outcome) st.s.lastEffect (st.s.owed.filter m) } := by
  unfold closeOwed
  simp only [Id.run_bind]
  generalize hres : (forIn st.s.owed (st, ([] : List Owed)) _ : Id (Stepping × List Owed)) = res
  obtain ⟨h1, h2⟩ : res.run.1 =
        { s := { st.s with lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
          effects := st.effects ++ emitted (closeOf st.s.issue outcome) st.s.lastEffect (st.s.owed.filter m) } ∧
      res.run.2 = st.s.owed.filter (fun o => !m o) := by
    rw [← hres]
    refine forIn_yield_induct (P := fun done (b : Stepping × List Owed) =>
      b.1 =
        { s := { st.s with lastEffect := lastAfter st.s.lastEffect (done.filter m) },
          effects := st.effects ++ emitted (closeOf st.s.issue outcome) st.s.lastEffect (done.filter m) } ∧
      b.2 = done.filter (fun o => !m o)) _ _ _ ⟨by simp [lastAfter, emitted], by simp⟩ ?_
    rintro done a ⟨b1, b2⟩ ⟨h1, h2⟩
    simp only at h1 h2
    subst h1 h2
    obtain ⟨he, hl⟩ := emitted_append (closeOf st.s.issue outcome) st.s.lastEffect (done.filter m) a
    by_cases hm : m a = true
    · refine ⟨_, by simp only [hm, Bool.not_true, Bool.false_eq_true, ↓reduceIte]; rfl, ?_⟩
      simp [List.filter_append, hm, he, hl, emit, closeOf]
    · refine ⟨_, by simp only [hm, Bool.not_false, ↓reduceIte]; rfl, ?_⟩
      simp [List.filter_append, hm]
  rw [h1, h2]
  by_cases hlen : (st.s.owed.filter (fun o => !m o)).length = st.s.owed.length
  · have hall : st.s.owed.filter (fun o => !m o) = st.s.owed :=
      List.filter_eq_self.mpr (List.length_filter_eq_length_iff.mp hlen)
    simp only [bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, Id.run_pure, hall]
  · simp only [bne_iff_ne, ne_eq, hlen, not_false_eq_true, ↓reduceIte, Id.run_pure]

theorem mootOwed_eq (st : Stepping) (m : Owed → Bool) (by_ : String) :
    mootOwed st m by_ =
      { s := { st.s with owed := st.s.owed.filter (fun o => !m o),
                         lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
        effects := st.effects ++ emitted (mootOf st.s.issue by_) st.s.lastEffect (st.s.owed.filter m) } := by
  unfold mootOwed
  simp only [Id.run_bind]
  generalize hres : (forIn st.s.owed (st, ([] : List Owed)) _ : Id (Stepping × List Owed)) = res
  obtain ⟨h1, h2⟩ : res.run.1 =
        { s := { st.s with lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
          effects := st.effects ++ emitted (mootOf st.s.issue by_) st.s.lastEffect (st.s.owed.filter m) } ∧
      res.run.2 = st.s.owed.filter (fun o => !m o) := by
    rw [← hres]
    refine forIn_yield_induct (P := fun done (b : Stepping × List Owed) =>
      b.1 =
        { s := { st.s with lastEffect := lastAfter st.s.lastEffect (done.filter m) },
          effects := st.effects ++ emitted (mootOf st.s.issue by_) st.s.lastEffect (done.filter m) } ∧
      b.2 = done.filter (fun o => !m o)) _ _ _ ⟨by simp [lastAfter, emitted], by simp⟩ ?_
    rintro done a ⟨b1, b2⟩ ⟨h1, h2⟩
    simp only at h1 h2
    subst h1 h2
    obtain ⟨he, hl⟩ := emitted_append (mootOf st.s.issue by_) st.s.lastEffect (done.filter m) a
    by_cases hm : m a = true
    · refine ⟨_, by simp only [hm, Bool.not_true, Bool.false_eq_true, ↓reduceIte]; rfl, ?_⟩
      simp [List.filter_append, hm, he, hl, emit, mootOf]
    · refine ⟨_, by simp only [hm, Bool.not_false, ↓reduceIte]; rfl, ?_⟩
      simp [List.filter_append, hm]
  rw [h1, h2]
  by_cases hlen : (st.s.owed.filter (fun o => !m o)).length = st.s.owed.length
  · have hall : st.s.owed.filter (fun o => !m o) = st.s.owed :=
      List.filter_eq_self.mpr (List.length_filter_eq_length_iff.mp hlen)
    simp only [bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, Id.run_pure, hall]
  · simp only [bne_iff_ne, ne_eq, hlen, not_false_eq_true, ↓reduceIte, Id.run_pure]

theorem mem_emitted_moot {issue by_ : String} {last : Core.EffectID} {l : List Owed} {f : Effect}
    (h : f ∈ emitted (mootOf issue by_) last l) : f.kind = EffectMoot ∧ f.moot.by_ = by_ := by
  obtain ⟨o, -, hf⟩ := mem_emitted h
  rw [hf]
  exact ⟨rfl, rfl⟩

theorem mem_emitted_close {issue outcome : String} {last : Core.EffectID} {l : List Owed} {f : Effect}
    (h : f ∈ emitted (closeOf issue outcome) last l) : f.kind = EffectClose := by
  obtain ⟨o, -, hf⟩ := mem_emitted h
  rw [hf]
  rfl

/-! ### The step's methods -/

theorem emit_eq (st : Stepping) (e : Effect) :
    emit st e =
      (st.s.lastEffect + 1,
       { s := { st.s with lastEffect := st.s.lastEffect + 1 },
         effects := st.effects ++ [{ e with id := st.s.lastEffect + 1 }] }) := rfl

theorem owe_eq (st : Stepping) (kind : EffectKind) (o : Owe) :
    owe st kind o =
      { s := { st.s with
          lastEffect := st.s.lastEffect + 1 + 1,
          owed := st.s.owed ++ [{ effect := st.s.lastEffect + 1, claim := o.claim, task := o.task,
                                  place := o.place, role := o.role, entry := o.entry }] },
        effects := st.effects ++ owedEffects st.s kind (st.s.lastEffect + 1) o } := by
  simp [owe, emit, owedEffects]

theorem rowOf_cons (x : Row) (rows : List Row) (task : String) (place : Int64) (role : String) :
    rowOf (x :: rows) task place role =
      if (x.task == task && x.place == place && x.role == role) = true then (x, true)
      else rowOf rows task place role := by
  unfold rowOf
  simp only [List.forIn_cons]
  split <;> rfl

theorem rowOf_key {rows : List Row} {task : String} {place : Int64} {role : String}
    (h : (rowOf rows task place role).2 = true) :
    (rowOf rows task place role).1.task = task ∧ (rowOf rows task place role).1.place = place ∧
      (rowOf rows task place role).1.role = role := by
  induction rows with
  | nil => simp [rowOf] at h
  | cons x rows ih =>
    rw [rowOf_cons] at h ⊢
    split
    · rename_i hx
      simpa [and_assoc] using hx
    · rename_i hx
      simp only [hx, Bool.false_eq_true, ↓reduceIte] at h
      exact ih h

theorem rowAt_key (rows : List Row) (task : String) (place : Int64) (role : String) :
    (rowAt rows task place role).task = task ∧ (rowAt rows task place role).place = place ∧
      (rowAt rows task place role).role = role := by
  have hk := @rowOf_key rows task place role
  unfold rowAt
  rcases hr : rowOf rows task place role with ⟨row, ok⟩
  rw [hr] at hk
  cases ok
  · simp
  · simpa using hk

theorem stepAt_line {t u : Task} (h : t.line = u.line) (p : Int64) : stepAt t p = stepAt u p := by
  unfold stepAt
  rw [h]

/--
Entering a step place keeps the task list and every row but the one of the place's role there, and
owes the step's task with its open after the moots of the tasks still owed there.
-/
theorem enter_step (st : Stepping) (t : Task) (mb : Bool) (c : Handoff)
    (hacc : ((stepAt t t.«at»).1.phase == Accepting) = false) :
    (enter st t mb c).s.tasks = st.s.tasks ∧
    (∀ y ∈ st.s.rows, ¬ (y.task = t.id ∧ y.place = t.«at» ∧ y.role = (stepAt t t.«at»).1.role) →
      y ∈ (enter st t mb c).s.rows) ∧
    ∃ pre L, (∀ f ∈ pre, f.kind = EffectMoot) ∧ (enter st t mb c).s.lastEffect = L + 1 + 1 ∧
      (enter st t mb c).effects = st.effects ++ pre ++ owedEffects st.s EffectOweTask (L + 1)
        { claim := (stepAt t t.«at»).1.claim, role := (stepAt t t.«at»).1.role, task := t.id,
          place := t.«at», phase := (stepAt t t.«at»).1.phase,
          entry := highestEntry st.s.runs (stepAt t t.«at»).1.role + 1, movedBack := mb, report := c } := by
  have hk := @rowOf_key st.s.rows t.id t.«at» (stepAt t t.«at»).1.role
  let m := fun o : Owed => o.task == t.id && o.place == t.«at» && o.role == (stepAt t t.«at»).1.role
  unfold enter
  simp only [hacc, Bool.false_eq_true, ↓reduceIte]
  split
  · rename_i hfound
    have hkey := hk hfound
    rw [Id.run_pure, mootOwed_eq, owe_eq]
    refine ⟨rfl, fun y hy hne => mem_putRow_of_mem hy (by simpa [hkey.1, hkey.2.1, hkey.2.2] using hne),
      emitted (mootOf st.s.issue MootEntrySuperseded) st.s.lastEffect (st.s.owed.filter m),
      lastAfter st.s.lastEffect (st.s.owed.filter m), fun f hf => (mem_emitted_moot hf).1, rfl, ?_⟩
    simp [owedEffects, m]
  · rw [Id.run_pure, mootOwed_eq, owe_eq]
    refine ⟨rfl, fun y hy _ => hy,
      emitted (mootOf st.s.issue MootEntrySuperseded) st.s.lastEffect (st.s.owed.filter m),
      lastAfter st.s.lastEffect (st.s.owed.filter m), fun f hf => (mem_emitted_moot hf).1, rfl, ?_⟩
    simp [owedEffects, m]

theorem enter_accepting (st : Stepping) (t : Task) (mb : Bool) (c : Handoff)
    (hacc : ((stepAt t t.«at»).1.phase == Accepting) = true) :
    enter st t mb c =
      { st with
        s := { st.s with
          runs := putRun st.s.runs
            { task := t.id, place := t.«at», role := (stepAt t t.«at»).1.role, claim := (stepAt t t.«at»).1.claim,
              entry := 0, movedBack := false, given := false } } } := by
  unfold enter
  simp only [hacc, ↓reduceIte, Id.run_pure]

/-! ### A case's facts, in the Bool forms the copy tests -/

theorem behindClause_eq_empty {rb : Bool} {c h : String} {mb : Bool} :
    behindClause rb c h mb = "" ↔ rb = true ∧ mb = false ∧ c ≠ "" ∧ c = h := by
  constructor
  · intro he
    simp only [behindClause, apply_ite Id.run, Id.run_pure] at he
    cases rb <;> cases mb <;> by_cases hc : c = "" <;> by_cases hch : c = h <;> by_cases hh : h = "" <;>
      simp_all
  · rintro ⟨rfl, rfl, hc, rfl⟩
    simp only [behindClause, apply_ite Id.run, Id.run_pure]
    simp [hc]

theorem OfTask.bools {s : State} {r : Report} (h : OfTask s r) :
    (appliedOf s.applied r.key).snd = false ∧ (r.write == WriteKeyReused) = false ∧
    (r.write == WriteFailed) = false ∧ (r.serving != s.generation || r.generation != s.generation) = false ∧
    (r.role == Architect) = false ∧ (taskIndex s.tasks r.task).snd = true ∧
    ((Case.task s r).state == TaskPassed) = false := by
  obtain ⟨⟨h1, h2, h3⟩, h4, h5, h6, h7, h8⟩ := h
  exact ⟨h1, beq_eq_false_iff_ne.mpr h2, beq_eq_false_iff_ne.mpr h3,
    by simp only [h4, h5, bne_self_eq_false, Bool.or_self], beq_eq_false_iff_ne.mpr h6, h7,
    beq_eq_false_iff_ne.mpr h8⟩

theorem worker_bool {w c : String} (h : w = "" ∨ c = "" ∨ c = w) :
    (w != "" && c != "" && c != w) = false := by
  rcases h with h | h | h <;> simp only [h, bne_self_eq_false, Bool.and_false, Bool.false_and]

theorem OfTheWorker.bools {s : State} {r : Report} (h : OfTheWorker s r) :
    (((stepAt (Case.task s r) (Case.place s r)).snd &&
        !(entryRun s.runs (Case.task s r).id (Case.place s r) r.role).snd) = true →
      ((stepAt (Case.task s r) (Case.place s r)).fst.claim != "" && r.claim != "" &&
        r.claim != (stepAt (Case.task s r) (Case.place s r)).fst.claim) = false) ∧
    (¬ ((stepAt (Case.task s r) (Case.place s r)).snd &&
        !(entryRun s.runs (Case.task s r).id (Case.place s r) r.role).snd) = true →
      ((Case.entry s r).claim != "" && r.claim != "" && r.claim != (Case.entry s r).claim) = false) := by
  obtain ⟨-, hw⟩ := h
  constructor
  · intro hc
    simp only [Case.worker, hc, ↓reduceIte] at hw
    exact worker_bool hw
  · intro hc
    simp only [Case.worker, hc, Bool.false_eq_true, ↓reduceIte] at hw
    exact worker_bool hw

theorem Judged.entry_bools {s : State} {r : Report} (h : Judged s r)
    (hD : (r.entry != 0 && (Case.entry s r).entry != 0 && r.entry != (Case.entry s r).entry) = true) :
    runsAt s.tasks (Case.stands s r) r.role = true ∧ ¬ r.entry > (Case.entry s r).entry ∧
      behindClause ((handoffOf (Case.stands s r)).fst != "") r.commit s.pullRequest.head
        (Case.entry s r).movedBack = "" := by
  obtain ⟨hw, ha, hb⟩ := h
  have hd : EntryDiffers s r := ⟨hw, by simpa only [Bool.and_eq_true, bne_iff_ne, and_assoc] using hD⟩
  have h1 : runsAt s.tasks (Case.stands s r) r.role = true := by
    cases hc : runsAt s.tasks (Case.stands s r) r.role
    · exact absurd ⟨hd, Or.inl hc⟩ ha
    · rfl
  have h2 : ¬ r.entry > (Case.entry s r).entry := fun hc => ha ⟨hd, Or.inr hc⟩
  have h3 : Answers s r := Classical.byContradiction fun hc => hb ⟨hd, h1, h2, hc⟩
  obtain ⟨h31, h32, h33, h34⟩ := h3
  exact ⟨h1, h2, behindClause_eq_empty.mpr ⟨by simpa only [bne_iff_ne] using h31, h32, h33, h34⟩⟩

theorem Current.bool {s : State} {r : Report} (h : Current s r) :
    (Case.reported s r == Case.stands s r &&
      (Case.stands s r != StepPhase || runsAt s.tasks StepPhase r.role)) = true := by
  obtain ⟨h1, h2⟩ := h
  simp only [Bool.and_eq_true, beq_iff_eq, Bool.or_eq_true, bne_iff_ne]
  exact ⟨h1, h2⟩

theorem RefusedLater.current_bools {s : State} {r : Report} (h : ¬ RefusedLater s r) (hc : Current s r) :
    s.lingers = false ∧
    (r.returnTo > 0 →
      (returnRefusal s.issue (Case.task s r) (Case.task s r).«at» (Case.reported s r) r.returnTo != "") = false) ∧
    (decide (r.failedTasks.length > 0) && !(s.attests && isStepPlace (Case.task s r) (Case.task s r).«at»)) =
      false ∧
    ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role &&
      r.body == "") = false ∧
    (!((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role) &&
      r.body != "") = false ∧
    ((Case.stands s r == Retro) && r.rating == 0 && r.mustRate) = false ∧
    (!(Case.stands s r == Retro) && r.rating != 0) = false := by
  simp only [RefusedLater, not_or] at h
  obtain ⟨-, hl, -, hrt, hft, hb, hrat⟩ := h
  have hsite : site s r = (Case.task s r).«at» := by simp only [site, hc, ↓reduceIte]
  refine ⟨by simpa only [Bool.not_eq_true] using hl, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro hpos
    simp only [ReturnRefused, hsite, not_and, Decidable.not_not] at hrt
    simp only [hrt hpos, bne_self_eq_false]
  · simp only [Bool.and_eq_false_iff, decide_eq_false_iff_not, Bool.not_eq_false', Bool.and_eq_true]
    by_cases hn : r.failedTasks = []
    · exact Or.inl (by simp only [hn, List.length_nil, Nat.lt_irrefl, not_false_eq_true, gt_iff_lt])
    · exact Or.inr (Classical.byContradiction fun hx => hft ⟨hn, fun hy => hx ⟨hy.2.1, hy.2.2⟩⟩)
  · simp only [Bool.and_eq_false_iff, bne_eq_false_iff_eq, beq_eq_false_iff_ne]
    by_cases ht : Takes s r
    · exact Or.inr fun hbody => hb (Or.inl ⟨ht, hbody⟩)
    · simp only [Takes, not_and] at ht
      by_cases h1 : (handoffOf (Case.reported s r)).fst = ""
      · exact Or.inl (Or.inl h1)
      · exact Or.inl (Or.inr (ht h1))
  · simp only [Bool.and_eq_false_iff, Bool.not_eq_false', Bool.and_eq_true, bne_iff_ne, beq_iff_eq,
      bne_eq_false_iff_eq]
    by_cases ht : Takes s r
    · exact Or.inl ht
    · exact Or.inr (Classical.byContradiction fun hbody => hb (Or.inr ⟨ht, hbody⟩))
  · simp only [Bool.and_eq_false_iff, beq_eq_false_iff_ne]
    by_cases hr : Case.stands s r = Retro
    · by_cases h0 : r.rating = 0
      · exact Or.inr (Classical.byContradiction fun hm => hrat (Or.inl ⟨⟨hc, hr⟩, h0, by simpa using hm⟩))
      · exact Or.inl (Or.inr h0)
    · exact Or.inl (Or.inl hr)
  · simp only [Bool.and_eq_false_iff, Bool.not_eq_false', beq_iff_eq, bne_eq_false_iff_eq]
    by_cases hr : Case.stands s r = Retro
    · exact Or.inl hr
    · exact Or.inr (Classical.byContradiction fun h0 => hrat (Or.inr ⟨fun h => hr h.2, h0⟩))

theorem takes_bool {s : State} {r : Report} :
    ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role) = true ↔
      Takes s r := by
  simp only [Bool.and_eq_true, bne_iff_ne, beq_iff_eq, Takes]

theorem stands_beq {s : State} {r : Report} {X : Phase} (h : Case.stands s r = X) (Y : Phase) :
    (Case.stands s r == Y) = (X == Y) := by rw [h]

/-! ### Branches a valid report goes past on either side -/

theorem ite_worker {c a b : Bool} {α : Type} {x z y : α} (ha : c = true → a = false)
    (hb : ¬ c = true → b = false) :
    (if c = true then (if a = true then x else y) else (if b = true then z else y)) = y := by
  by_cases hc : c = true
  · simp [hc, ha hc]
  · simp [hc, hb hc]

theorem ite_entry {d ra : Bool} {gt : Prop} [Decidable gt] {cl : String} {α : Type} {x1 x2 x3 y : α}
    (h : d = true → ra = true ∧ ¬ gt ∧ cl = "") :
    (if d = true then (if (!ra) = true then x1 else if gt then x2 else if (cl != "") = true then x3 else y)
      else y) = y := by
  by_cases hd : d = true
  · obtain ⟨h1, h2, h3⟩ := h hd
    simp [hd, h1, h2, h3]
  · simp [hd]

theorem ite_return {p : Prop} [Decidable p] {w : String} {α : Type} {x y : α} (h : p → (w != "") = false) :
    (if p then (if (w != "") = true then x else y) else y) = y := by
  by_cases hp : p
  · simp [hp, h hp]
  · simp [hp]

/-! ### A taken report -/

/-- The step once rule 17 took `r`: the key spent, the row completed, `movedAt` the time, and the wait
of the task owed for `r`'s run closed as advanced. -/
def taken (s : State) (t : Core.Time) (r : Report) : Stepping :=
  closeOwed { s := { s with applied := putApplied s.applied { key := r.key, report := r.body },
                            rows := putRow s.rows (completedRow s t r), movedAt := t }, effects := [] }
    (fun o => o.task == (Case.task s r).id && o.place == Case.place s r && o.role == r.role &&
      o.entry == (Case.entry s r).entry) OutcomeAdvanced

theorem takes_false {s : State} {r : Report} (h : ¬ Takes s r) :
    ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role) = false :=
  Bool.eq_false_iff.mpr fun h' => h (takes_bool.mp h')

/-- A valid passing report: `report` moves `T` on from the taken step. -/
theorem report_moves {s : State} {t : Core.Time} {r : Report} (hJ : Judged s r) (hR : ¬ RefusedLater s r)
    (hC : Current s r) (hP : Passing s r) :
    report s t r = ((moveOn (taken s t r) (Case.index s r) (carried s t r) (ended s r)).s,
      (moveOn (taken s t r) (Case.index s r) (carried s t r) (ended s r)).effects) := by
  obtain ⟨f1, f2, f3, f4, f5, f6, f7⟩ := hJ.1.1.bools
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fc := hC.bool
  obtain ⟨g1, g2, g3, g4, g5, g6, g7⟩ := RefusedLater.current_bools hR hC
  simp only [report, Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and,
    Bool.and_true, Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
    Bool.and_self, bne_self_eq_false, Id.run_pure, f1, f2, f3, f4, f5, f6, f7, fc, g1, g3, g4, g5, g6, g7]
  rw [ite_worker fw1 fw2, ite_entry hJ.entry_bools, ite_return g2]
  have hER : EndsRetro s r ↔ Case.stands s r = Retro := ⟨fun h => h.2, fun h => ⟨hC, h⟩⟩
  rcases hP with hst | hst | ⟨hst, hpr, hgh⟩ | ⟨hst | hst, hv⟩ | ⟨hst, hdec, hhead⟩
  · simp only [stands_beq hst, Planning, Retro, String.reduceBEq, beq_self_eq_true, Bool.false_eq_true,
      ↓reduceIte, Bool.true_or]
    have hE : ¬ EndsRetro s r := fun h => absurd ((hER.mp h).symm.trans hst) (by decide)
    by_cases hT : Takes s r
    · simp only [takes_bool.mpr hT, Bool.not_true, Bool.false_eq_true, ↓reduceIte, taken, carried, completedRow,
        hE, hT, ended]
      rfl
    · simp only [takes_false hT, Bool.not_false, ↓reduceIte, taken, carried, completedRow, hE, hT, ended]
      rfl
  · simp only [stands_beq hst, Planning, Retro, String.reduceBEq, beq_self_eq_true, Bool.false_eq_true,
      ↓reduceIte, Bool.true_or, Bool.or_true]
    have hE : EndsRetro s r := hER.mpr hst
    by_cases hT : Takes s r
    · simp only [takes_bool.mpr hT, Bool.not_true, Bool.false_eq_true, ↓reduceIte, taken, carried, completedRow,
        hE, hT, ended]
      rfl
    · simp only [takes_false hT, Bool.not_false, ↓reduceIte, taken, carried, completedRow, hE, hT, ended]
      rfl
  all_goals
    have hE : ¬ EndsRetro s r := fun h => by
      have := (hER.mp h).symm.trans hst
      revert this
      decide
  · have i1 : (r.gitHubUnread && s.pullRequest.state == PullRequestOpen && s.pullRequest.head != r.commit) =
        false :=
      Bool.eq_false_iff.mpr fun h => hgh (by simpa only [Bool.and_eq_true, beq_iff_eq, bne_iff_ne, and_assoc] using h)
    have i2 : (s.pullRequest.state == PullRequestOpen || s.pullRequest.state == PullRequestMerged) = true := by
      simpa only [Bool.or_eq_true, beq_iff_eq] using hpr
    simp only [stands_beq hst, Planning, Retro, Implementing, String.reduceBEq, beq_self_eq_true,
      Bool.false_eq_true, ↓reduceIte, Bool.false_or, i1, i2]
    by_cases hT : Takes s r
    · simp only [takes_bool.mpr hT, Bool.not_true, Bool.false_eq_true, ↓reduceIte, taken, carried, completedRow,
        hE, hT, ended]
      rfl
    · simp only [takes_false hT, Bool.not_false, ↓reduceIte, taken, carried, completedRow, hE, hT, ended]
      rfl
  all_goals
    first
    | (have i1 : (r.verdict == VerdictPass) = true := beq_iff_eq.mpr hv
       simp only [stands_beq hst, Planning, Retro, Implementing, Testing, StepPhase, String.reduceBEq,
         beq_self_eq_true, Bool.false_eq_true, ↓reduceIte, Bool.false_or, Bool.or_true, Bool.true_or, i1])
    | (have i1 : ((Case.row s r).decision == DecisionChangesRequested) = false := by rw [hdec]; decide
       have i2 : ((Case.row s r).decision == DecisionApproved &&
           (Case.row s r).decisionHead == s.pullRequest.head) = true := by
         simp only [hdec, hhead, beq_self_eq_true, Bool.and_self]
       simp only [stands_beq hst, Planning, Retro, Implementing, Testing, StepPhase, Reviewing, String.reduceBEq,
         beq_self_eq_true, Bool.false_eq_true, ↓reduceIte, Bool.false_or, Bool.or_false, i1, i2])
    by_cases hT : Takes s r
    · simp only [takes_bool.mpr hT, Bool.not_true, Bool.false_eq_true, ↓reduceIte, taken, carried, completedRow,
        hE, hT, ended]
      rfl
    · simp only [takes_false hT, Bool.not_false, ↓reduceIte, taken, carried, completedRow, hE, hT, ended]
      rfl

/-- A valid failed report: `report` returns `T`'s work from the taken step, to `target`. -/
theorem report_returns {s : State} {t : Core.Time} {r : Report} (hJ : Judged s r) (hR : ¬ RefusedLater s r)
    (hC : Current s r) (hF : Failed s r) :
    ∃ arg, (if arg == 0 then returnTarget (Case.task s r) else arg) = target s r ∧
      report s t r = ((returnWork (taken s t r) (Case.index s r) arg (carried s t r) (ended s r)).s,
        (returnWork (taken s t r) (Case.index s r) arg (carried s t r) (ended s r)).effects) := by
  obtain ⟨f1, f2, f3, f4, f5, f6, f7⟩ := hJ.1.1.bools
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fc := hC.bool
  obtain ⟨g1, g2, g3, g4, g5, g6, g7⟩ := RefusedLater.current_bools hR hC
  have hER : EndsRetro s r ↔ Case.stands s r = Retro := ⟨fun h => h.2, fun h => ⟨hC, h⟩⟩
  simp only [report, Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and,
    Bool.and_true, Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
    Bool.and_self, bne_self_eq_false, Id.run_pure, f1, f2, f3, f4, f5, f6, f7, fc, g1, g3, g4, g5, g6, g7]
  rw [ite_worker fw1 fw2, ite_entry hJ.entry_bools, ite_return g2]
  rcases hF with ⟨hst', hv, hpos⟩ | ⟨hst, hdec⟩
  · have hte : (if r.returnTo == 0 then returnTarget (Case.task s r) else r.returnTo) = target s r := by
      by_cases h0 : r.returnTo = 0
      · simp [target, h0]
      · have : r.returnTo > 0 := Int64.lt_of_le_of_ne hpos (Ne.symm h0)
        simp [target, h0, hst', this]
    have i1 : (r.verdict == VerdictPass) = false := by rw [hv]; decide
    have i2 : (r.verdict == VerdictFail) = true := by rw [hv]; decide
    refine ⟨r.returnTo, hte, ?_⟩
    rcases hst' with hst | hst <;>
    · have hE : ¬ EndsRetro s r := fun h => by
        have := (hER.mp h).symm.trans hst
        revert this
        decide
      simp only [stands_beq hst, Planning, Retro, Implementing, Testing, StepPhase, String.reduceBEq,
        beq_self_eq_true, Bool.false_eq_true, ↓reduceIte, Bool.false_or, Bool.or_true, Bool.true_or, i1, i2]
      by_cases hT : Takes s r
      · simp only [takes_bool.mpr hT, Bool.not_true, Bool.false_eq_true, ↓reduceIte, taken, carried,
          completedRow, hE, hT, ended]
        rfl
      · simp only [takes_false hT, Bool.not_false, ↓reduceIte, taken, carried, completedRow, hE, hT, ended]
        rfl
  · have hE : ¬ EndsRetro s r := fun h => by
      have := (hER.mp h).symm.trans hst
      revert this
      decide
    have i1 : ((Case.row s r).decision == DecisionChangesRequested) = true := by rw [hdec]; rfl
    refine ⟨0, by simp [target, hst, Reviewing, Testing, StepPhase], ?_⟩
    simp only [stands_beq hst, Planning, Retro, Implementing, Testing, StepPhase, Reviewing, String.reduceBEq,
      beq_self_eq_true, Bool.false_eq_true, ↓reduceIte, Bool.false_or, Bool.or_false, i1]
    by_cases hT : Takes s r
    · simp only [takes_bool.mpr hT, Bool.not_true, Bool.false_eq_true, ↓reduceIte, taken, carried,
        completedRow, hE, hT, ended]
      rfl
    · simp only [takes_false hT, Bool.not_false, ↓reduceIte, taken, carried, completedRow, hE, hT, ended]
      rfl

theorem moveOn_done (st : Stepping) (ti : Nat) (c : Handoff) (e : Notice)
    (h : (st.s.tasks.getD ti default).«at» + 1 > Int64.ofNat (st.s.tasks.getD ti default).line.length) :
    moveOn st ti c e =
      { s := { st.s with tasks := st.s.tasks.set ti { st.s.tasks.getD ti default with state := TaskDone },
                         lastEffect := st.s.lastEffect + 1 },
        effects := st.effects ++ [{ (default : Effect) with
          id := st.s.lastEffect + 1, kind := EffectNotice, notice := e }] } := by
  unfold moveOn
  simp only [h, ↓reduceIte, Id.run_pure, putTask, emit_eq]

theorem moveOn_next (st : Stepping) (ti : Nat) (c : Handoff) (e : Notice) {T' : Task}
    (hT' : T' = { st.s.tasks.getD ti default with «at» := (st.s.tasks.getD ti default).«at» + 1 })
    (h : ¬ (st.s.tasks.getD ti default).«at» + 1 > Int64.ofNat (st.s.tasks.getD ti default).line.length) :
    moveOn st ti c e =
      (emit (enter { st with s := { st.s with tasks := st.s.tasks.set ti T' } } T' false c)
        { (default : Effect) with kind := EffectNotice, notice := e }).2 := by
  subst hT'
  unfold moveOn
  simp only [h, ↓reduceIte, Id.run_pure, putTask]

theorem taken_s (s : State) (t : Core.Time) (r : Report) :
    (taken s t r).s.tasks = s.tasks ∧ (taken s t r).s.runs = s.runs ∧ (taken s t r).s.issue = s.issue ∧
    (taken s t r).s.owner = s.owner ∧ (taken s t r).s.rows = putRow s.rows (completedRow s t r) ∧
    (∀ f ∈ (taken s t r).effects, f.kind = EffectClose) := by
  simp only [taken, closeOwed_eq, List.nil_append, true_and]
  exact fun f hf => mem_emitted_close hf

theorem completedRow_key (s : State) (t : Core.Time) (r : Report) :
    (completedRow s t r).task = (Case.task s r).id ∧ (completedRow s t r).place = Case.place s r ∧
      (completedRow s t r).role = r.role := by
  have := rowAt_key s.rows (Case.task s r).id (Case.place s r) r.role
  unfold completedRow
  split <;> exact this

/-- Clause 7's outcome. -/
theorem advances {s : State} {t : Core.Time} {r : Report} (hJ : Judged s r) (hR : ¬ RefusedLater s r)
    (hC : Current s r) (hP : Passing s r) : Advances s t r (report s t r).1 (report s t r).2 := by
  rw [report_moves hJ hR hC hP]
  obtain ⟨hts, hruns, hiss, hown, hrows, hcl⟩ := taken_s s t r
  have hT : (taken s t r).s.tasks.getD (Case.index s r) default = Case.task s r := by rw [hts]
  unfold Advances
  refine ⟨fun hn => ?_, fun hn => ?_⟩
  · rw [moveOn_done _ _ _ _ (by rw [hT]; exact hn)]
    refine ⟨by simp only [hT, hts], by simp only [hrows]; exact mem_putRow_self _ _, _, hcl, ?_⟩
    simp only [hT, endedEffect, ended]
  · rw [moveOn_next _ _ _ _ (T' := { Case.task s r with «at» := (Case.task s r).«at» + 1 }) (by rw [hT])
      (by rw [hT]; exact hn)]
    have hstep : stepAt { Case.task s r with «at» := (Case.task s r).«at» + 1 }
        ({ Case.task s r with «at» := (Case.task s r).«at» + 1 } : Task).«at» =
        stepAt (Case.task s r) ((Case.task s r).«at» + 1) := stepAt_line rfl _
    have hkey := completedRow_key s t r
    by_cases hacc : ((stepAt (Case.task s r) ((Case.task s r).«at» + 1)).1.phase == Accepting) = true
    · rw [enter_accepting _ _ _ _ (by rw [hstep]; exact hacc)]
      simp only [emit_eq]
      refine ⟨by simp only [hts], fun h => absurd (beq_iff_eq.mp hacc) h, fun _ => ⟨?_, ?_, _, hcl, ?_⟩⟩
      · simp only [hrows]
        exact mem_putRow_self _ _
      · rw [hstep]
        exact mem_putRun_self _ _
      · simp only [endedEffect, ended]
    · have hacc' : ((stepAt { Case.task s r with «at» := (Case.task s r).«at» + 1 }
          ({ Case.task s r with «at» := (Case.task s r).«at» + 1 } : Task).«at»).1.phase == Accepting) =
            false := by
        rw [hstep]
        simpa using hacc
      obtain ⟨htasks, hrows', pre, L, hpre, hlast, heff⟩ := enter_step _ _ false (carried s t r) hacc'
      simp only [emit_eq]
      refine ⟨by rw [htasks]; simp only [hts], fun _ => ⟨fun hne => hrows' _ ?_ ?_, (taken s t r).effects ++ pre,
        L + 1, ?_, by rw [hlast], ?_⟩, fun h => absurd h (by simpa using hacc)⟩
      · simp only [hrows]
        exact mem_putRow_self _ _
      · rw [hstep, hkey.1, hkey.2.1, hkey.2.2]
        rintro ⟨-, h1, h2⟩
        rcases hne with hne | hne
        · exact hne h1
        · exact hne h2
      · intro f hf
        rcases List.mem_append.mp hf with hf | hf
        · exact Or.inl (hcl f hf)
        · exact Or.inr (hpre f hf)
      · rw [heff, hlast]
        simp only [hstep, hruns, owedEffects, hiss, hown, endedEffect, ended, List.append_assoc, List.cons_append,
          List.nil_append]

theorem returnWork_back (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (e : Notice) {T' : Task}
    (htg : (if rt == 0 then returnTarget (st.s.tasks.getD ti default) else rt) ≠ 0)
    (hT' : T' = { st.s.tasks.getD ti default with
      «at» := if rt == 0 then returnTarget (st.s.tasks.getD ti default) else rt,
      pass := (st.s.tasks.getD ti default).pass + 1 }) :
    returnWork st ti rt c e =
      (emit (enter { st with s := { st.s with tasks := st.s.tasks.set ti T' } } T' true c)
        { (default : Effect) with kind := EffectNotice, notice := e }).2 := by
  subst hT'
  unfold returnWork
  by_cases h0 : rt = 0
  · simp only [h0, beq_self_eq_true, ↓reduceIte] at htg ⊢
    simp only [beq_iff_eq, htg, ↓reduceIte, Id.run_pure, putTask]
  · simp only [h0, beq_iff_eq, ↓reduceIte] at htg ⊢
    simp only [h0, ↓reduceIte, Id.run_pure, putTask]

theorem returnWork_stop (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (e : Notice)
    (htg : (if rt == 0 then returnTarget (st.s.tasks.getD ti default) else rt) = 0) :
    let T := st.s.tasks.getD ti default
    let why := unreturnedReason T.«at» (stepAt T T.«at»).1.role
    let T' := { T with state := TaskStopped, stoppedReason := why }
    let st1 := mootOwed { st with s := { st.s with tasks := st.s.tasks.set ti T' } } (fun o => o.task == T.id)
      MootTaskStopped
    returnWork st ti rt c e =
      (emit (emit st1 { (default : Effect) with
          kind := EffectStop,
          notice := { (default : Notice) with
            to := st1.s.owner, kind := NoticeTaskStopped, task := T.id, place := T.«at»,
            why := stoppedSentence st1.s.issue T.id why } }).2
        { (default : Effect) with
          kind := EffectOpen,
          «open» := { kind := ObligationNotice, subject := st1.s.issue ++ "/" ++ T.id,
                      episode := st1.s.lastEffect + 1, owner := st1.s.owner, workLimit := Core.NoticeBound,
                      «until» := 0 } }).2 := by
  unfold returnWork
  by_cases h0 : rt = 0
  · simp only [h0, beq_self_eq_true, ↓reduceIte] at htg ⊢
    simp only [beq_iff_eq, htg, ↓reduceIte, Id.run_pure, putTask, emit_eq]
  · simp only [h0, beq_iff_eq, ↓reduceIte] at htg

theorem taken_owed (s : State) (t : Core.Time) (r : Report) :
    (taken s t r).s.owed = s.owed.filter (fun o => !(o.task == (Case.task s r).id && o.place == Case.place s r &&
      o.role == r.role && o.entry == (Case.entry s r).entry)) ∧
    (taken s t r).effects = emitted (closeOf s.issue OutcomeAdvanced) s.lastEffect
      (s.owed.filter (fun o => o.task == (Case.task s r).id && o.place == Case.place s r &&
        o.role == r.role && o.entry == (Case.entry s r).entry)) := by
  simp only [taken, closeOwed_eq, List.nil_append, and_self]

theorem filter_stop (l : List Owed) (id : String) (q : Owed → Bool)
    (hq : ∀ o, q o = true → (o.task == id) = true) :
    (l.filter (fun o => !q o)).filter (fun o => !(o.task == id)) = l.filter (fun o => o.task != id) := by
  rw [List.filter_filter]
  apply List.filter_congr
  intro o _
  cases h : (o.task == id)
  · cases hq' : q o
    · simp [h, bne]
    · simp [hq o hq'] at h
  · simp [h, bne]

theorem adv_task {s : State} {r : Report} (o : Owed)
    (h : (o.task == (Case.task s r).id && o.place == Case.place s r && o.role == r.role &&
      o.entry == (Case.entry s r).entry) = true) : (o.task == (Case.task s r).id) = true := by
  simp only [Bool.and_eq_true] at h
  exact h.1.1.1

/-- Clause 8's outcome. -/
theorem returns {s : State} {t : Core.Time} {r : Report} (hJ : Judged s r) (hR : ¬ RefusedLater s r)
    (hC : Current s r) (hF : Failed s r) : Returns s t r (report s t r).1 (report s t r).2 := by
  obtain ⟨arg, harg, hrep⟩ := report_returns (t := t) hJ hR hC hF
  rw [hrep]
  obtain ⟨hts, hruns, hiss, hown, hrows, hcl⟩ := taken_s s t r
  have hT : (taken s t r).s.tasks.getD (Case.index s r) default = Case.task s r := by rw [hts]
  have hkey := completedRow_key s t r
  unfold Returns
  -- `target` unfolds to an `if` on a `Prop`; held opaque, it costs no reduction in what follows.
  generalize target s r = n at harg ⊢
  refine ⟨fun hn => ?_, fun hn => ?_⟩
  · rw [returnWork_back _ _ _ _ _ (T' := { Case.task s r with «at» := n, pass := (Case.task s r).pass + 1 })
      (by rw [hT, harg]; exact hn) (by rw [hT, harg])]
    have hstep : stepAt { Case.task s r with «at» := n, pass := (Case.task s r).pass + 1 }
        ({ Case.task s r with «at» := n, pass := (Case.task s r).pass + 1 } : Task).«at» =
        stepAt (Case.task s r) n := stepAt_line rfl _
    by_cases hacc : ((stepAt (Case.task s r) n).1.phase == Accepting) = true
    · rw [enter_accepting _ _ _ _ (by rw [hstep]; exact hacc)]
      simp only [emit_eq]
      refine ⟨by simp only [hts], fun h => absurd (beq_iff_eq.mp hacc) h, fun _ => ⟨?_, ?_, _, hcl, ?_⟩⟩
      · simp only [hrows]
        exact mem_putRow_self _ _
      · rw [hstep]
        exact mem_putRun_self _ _
      · simp only [endedEffect, ended]
    · have hacc' : ((stepAt { Case.task s r with «at» := n, pass := (Case.task s r).pass + 1 }
          ({ Case.task s r with «at» := n, pass := (Case.task s r).pass + 1 } : Task).«at»).1.phase ==
            Accepting) = false := by
        rw [hstep]
        simpa using hacc
      obtain ⟨htasks, hrows', pre, L, hpre, hlast, heff⟩ := enter_step _ _ true (carried s t r) hacc'
      simp only [emit_eq]
      refine ⟨by rw [htasks]; simp only [hts], fun _ => ⟨fun hne => hrows' _ ?_ ?_, (taken s t r).effects ++ pre,
        L + 1, ?_, by rw [hlast], ?_⟩, fun h => absurd h (by simpa using hacc)⟩
      · simp only [hrows]
        exact mem_putRow_self _ _
      · rw [hstep, hkey.1, hkey.2.1, hkey.2.2]
        rintro ⟨-, h1, h2⟩
        rcases hne with hne | hne
        · exact hne h1
        · exact hne h2
      · intro f hf
        rcases List.mem_append.mp hf with hf | hf
        · exact Or.inl (hcl f hf)
        · exact Or.inr (hpre f hf)
      · rw [heff, hlast]
        simp only [hstep, hruns, owedEffects, hiss, hown, endedEffect, ended, List.append_assoc, List.cons_append,
          List.nil_append]
  · rw [returnWork_stop _ _ _ _ _ (by rw [hT, harg]; exact hn)]
    obtain ⟨howed, heffs⟩ := taken_owed s t r
    simp only [hT, mootOwed_eq, emit_eq, hts, hiss, hown, howed, heffs]
    refine ⟨trivial, by rw [hrows]; exact mem_putRow_self _ _, filter_stop _ _ _ adv_task,
      emitted (closeOf s.issue OutcomeAdvanced) s.lastEffect
          (s.owed.filter (fun o => o.task == (Case.task s r).id && o.place == Case.place s r &&
            o.role == r.role && o.entry == (Case.entry s r).entry)) ++
        emitted (mootOf s.issue MootTaskStopped) (taken s t r).s.lastEffect
          ((s.owed.filter (fun o => !(o.task == (Case.task s r).id && o.place == Case.place s r &&
            o.role == r.role && o.entry == (Case.entry s r).entry))).filter
              (fun o => o.task == (Case.task s r).id)),
      lastAfter (taken s t r).s.lastEffect
          ((s.owed.filter (fun o => !(o.task == (Case.task s r).id && o.place == Case.place s r &&
            o.role == r.role && o.entry == (Case.entry s r).entry))).filter
              (fun o => o.task == (Case.task s r).id)) + 1, ?_, ?_, rfl, ?_⟩
    · intro f hf
      rcases List.mem_append.mp hf with hf | hf
      · exact Or.inl (mem_emitted_close hf)
      · exact Or.inr (mem_emitted_moot hf)
    · intro o ho htask
      by_cases ha : (o.task == (Case.task s r).id && o.place == Case.place s r && o.role == r.role &&
          o.entry == (Case.entry s r).entry) = true
      · have hm : o ∈ s.owed.filter (fun o => o.task == (Case.task s r).id && o.place == Case.place s r &&
            o.role == r.role && o.entry == (Case.entry s r).entry) := List.mem_filter.mpr ⟨ho, ha⟩
        obtain ⟨f, hf, he⟩ := emitted_mem (mk := closeOf s.issue OutcomeAdvanced) (last := s.lastEffect) hm
        refine ⟨f, List.mem_append_left _ hf, Or.inl ⟨by rw [he]; rfl, by rw [he]; rfl⟩⟩
      · have hm : o ∈ (s.owed.filter (fun o => !(o.task == (Case.task s r).id && o.place == Case.place s r &&
            o.role == r.role && o.entry == (Case.entry s r).entry))).filter
              (fun o => o.task == (Case.task s r).id) :=
          List.mem_filter.mpr ⟨List.mem_filter.mpr ⟨ho, by rw [Bool.not_eq_true']; exact Bool.eq_false_iff.mpr ha⟩,
            beq_iff_eq.mpr htask⟩
        obtain ⟨f, hf, he⟩ := emitted_mem (mk := mootOf s.issue MootTaskStopped)
          (last := (taken s t r).s.lastEffect) hm
        refine ⟨f, List.mem_append_right _ hf, Or.inr ⟨by rw [he]; rfl, by rw [he]; rfl⟩⟩
    · simp only [stopEffects, List.append_assoc, List.singleton_append]

/-! ### Clauses 1 to 5 -/

theorem step_report (s : State) (t : Core.Time) (r : Report) : step s (NewReport t r) = report s t r := by
  simp only [step, NewReport, beq_self_eq_true, ↓reduceIte]

theorem refuse_eq (st : Stepping) (status : Int64) (code words : String) :
    refuse st status code words =
      ({ st.s with lastEffect := st.s.lastEffect + 1 },
       st.effects ++ [{ (default : Effect) with
         id := st.s.lastEffect + 1, kind := EffectRefuse, refuse := { status, code, words } }]) := rfl

theorem report_appliedSame {s : State} {t : Core.Time} {r : Report} (h : AppliedSame s r) :
    report s t r = (s, []) := by
  obtain ⟨h1, h2⟩ := h
  have h2' : ((appliedOf s.applied r.key).fst.report == r.body) = true := beq_iff_eq.mpr h2
  simp only [report, h1, h2', ↓reduceIte, Id.run_pure]

theorem report_changedRetry {s : State} {t : Core.Time} {r : Report} (h : ChangedRetry s r) :
    report s t r = refuse { s, effects := [] } 409 "HANDOFF_RETRY_CHANGED" (retryChangedWords s.issue) := by
  rcases h with ⟨h1, h2⟩ | ⟨h1, h2⟩
  · have h2' : ((appliedOf s.applied r.key).fst.report == r.body) = false := beq_eq_false_iff_ne.mpr h2
    simp only [report, h1, h2', Bool.false_eq_true, ↓reduceIte, Id.run_pure]
  · have h2' : (r.write == WriteKeyReused) = true := beq_iff_eq.mpr h2
    simp only [report, h1, h2', Bool.false_eq_true, ↓reduceIte, Id.run_pure]

theorem report_stale {s : State} {t : Core.Time} {r : Report} (h : StaleAttempt s r) :
    ∃ w, report s t r = refuseSpent { s, effects := [] } r "HANDOFF_STALE_GENERATION" w := by
  obtain ⟨⟨h1, h2, h3⟩, h4⟩ := h
  have h4' : (r.serving != s.generation || r.generation != s.generation) = true := by
    simpa only [Bool.or_eq_true, bne_iff_ne] using h4
  simp only [report, h1, beq_eq_false_iff_ne.mpr h2, beq_eq_false_iff_ne.mpr h3, h4', Bool.false_eq_true,
    ↓reduceIte, Id.run_pure]
  split
  · exact ⟨_, rfl⟩
  · exact ⟨_, rfl⟩

theorem report_author {s : State} {t : Core.Time} {r : Report} (h : AnotherAuthor s r) :
    ∃ w, report s t r = refuse { s, effects := [] } 409 "HANDOFF_NOT_THE_STEPS_WORKER" w := by
  obtain ⟨hT, hw1, hw2, hw3⟩ := h
  obtain ⟨f1, f2, f3, f4, f5, f6, f7⟩ := hT.bools
  by_cases hc : ((stepAt (Case.task s r) (Case.place s r)).snd &&
      !(entryRun s.runs (Case.task s r).id (Case.place s r) r.role).snd) = true
  · have hR7 : ((stepAt (Case.task s r) (Case.place s r)).fst.claim != "" && r.claim != "" &&
        r.claim != (stepAt (Case.task s r) (Case.place s r)).fst.claim) = true := by
      simp only [Case.worker, hc, ↓reduceIte] at hw1 hw3
      simp only [Bool.and_eq_true, bne_iff_ne]
      exact ⟨⟨hw1, hw2⟩, hw3⟩
    simp only [report, f1, f2, f3, f4, f5, f6, f7, hc, hR7, Bool.false_eq_true, Bool.not_true, ↓reduceIte,
      Id.run_pure]
    exact ⟨_, rfl⟩
  · have hR7 : ((Case.entry s r).claim != "" && r.claim != "" && r.claim != (Case.entry s r).claim) = true := by
      simp only [Case.worker, hc, Bool.false_eq_true, ↓reduceIte] at hw1 hw3
      simp only [Bool.and_eq_true, bne_iff_ne]
      exact ⟨⟨hw1, hw2⟩, hw3⟩
    simp only [report, f1, f2, f3, f4, f5, f6, f7, hc, hR7, Bool.false_eq_true, Bool.not_true, ↓reduceIte,
      Id.run_pure]
    exact ⟨_, rfl⟩

theorem EntryDiffers.bool {s : State} {r : Report} (h : EntryDiffers s r) :
    (r.entry != 0 && (Case.entry s r).entry != 0 && r.entry != (Case.entry s r).entry) = true := by
  obtain ⟨-, h1, h2, h3⟩ := h
  simp only [Bool.and_eq_true, bne_iff_ne]
  exact ⟨⟨h1, h2⟩, h3⟩

theorem report_ahead {s : State} {t : Core.Time} {r : Report} (h : StaleEntryAhead s r) :
    ∃ code w, report s t r = refuse { s, effects := [] } 409 code w := by
  obtain ⟨hd, ha⟩ := h
  obtain ⟨f1, f2, f3, f4, f5, f6, f7⟩ := hd.1.1.bools
  obtain ⟨fw1, fw2⟩ := hd.1.bools
  have fd := hd.bool
  rcases ha with ha | ha
  · simp only [report, f1, f2, f3, f4, f5, f6, f7, fd, ha, Bool.false_eq_true, Bool.not_true, Bool.not_false,
      ↓reduceIte, Id.run_pure]
    rw [ite_worker fw1 fw2]
    exact ⟨_, _, rfl⟩
  · by_cases hra : runsAt s.tasks (Case.stands s r) r.role = true
    · simp only [report, f1, f2, f3, f4, f5, f6, f7, fd, hra, ha, Bool.false_eq_true, Bool.not_true,
        Bool.not_false, ↓reduceIte, Id.run_pure]
      rw [ite_worker fw1 fw2]
      exact ⟨_, _, rfl⟩
    · simp only [report, f1, f2, f3, f4, f5, f6, f7, fd, Bool.eq_false_iff.mpr hra, Bool.false_eq_true,
        Bool.not_true, Bool.not_false, ↓reduceIte, Id.run_pure]
      rw [ite_worker fw1 fw2]
      exact ⟨_, _, rfl⟩

theorem report_behind {s : State} {t : Core.Time} {r : Report} (h : StaleEntryBehind s r) :
    ∃ w, report s t r =
      refuse (if owes s.owed r.claim (Case.entry s r) = true then { s, effects := [] }
        else owe { s, effects := [] } EffectOweEntry
          { claim := r.claim, role := (Case.entry s r).role, task := (Case.entry s r).task,
            place := (Case.entry s r).place, phase := (stepAt (Case.task s r) (Case.entry s r).place).1.phase,
            entry := (Case.entry s r).entry, movedBack := (Case.entry s r).movedBack, report := default })
        409 "HANDOFF_STALE_ENTRY" w := by
  obtain ⟨hd, hra, hgt, hans⟩ := h
  obtain ⟨f1, f2, f3, f4, f5, f6, f7⟩ := hd.1.1.bools
  obtain ⟨fw1, fw2⟩ := hd.1.bools
  have fd := hd.bool
  have hcl : (behindClause ((handoffOf (Case.stands s r)).fst != "") r.commit s.pullRequest.head
      (Case.entry s r).movedBack != "") = true := by
    rw [bne_iff_ne, ne_eq, behindClause_eq_empty]
    rintro ⟨h1, h2, h3, h4⟩
    exact hans ⟨by simpa only [bne_iff_ne] using h1, h2, h3, h4⟩
  simp only [report, f1, f2, f3, f4, f5, f6, f7, fd, hra, hgt, hcl, Bool.false_eq_true, Bool.not_true,
    Bool.not_false, ↓reduceIte, Id.run_pure]
  rw [ite_worker fw1 fw2]
  cases ho : owes s.owed r.claim (Case.entry s r)
  · simp only [Bool.not_false, ↓reduceIte, Bool.false_eq_true]
    exact ⟨_, rfl⟩
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    exact ⟨_, rfl⟩

/-! ### Clause 6 -/

/-- Clause 6's outcome of one step's result. -/
def Invalidated (s : State) (out : State × List Effect) : Prop :=
  Unchanged s out.1 ∧ RefusedOnly s out.2

theorem inv_refuse (s : State) (status : Int64) (code words : String) :
    Invalidated s (refuse { s, effects := [] } status code words) := by
  refine ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl⟩, _, ?_, Or.inl rfl⟩
  rfl

theorem inv_spent (s : State) (r : Report) (code words : String) :
    Invalidated s (refuseSpent { s, effects := [] } r code words) := by
  refine ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl⟩, _, ?_, Or.inl rfl⟩
  rfl

theorem inv_late (s : State) (r : Report) (e : Effect) (code words : String)
    (he : e.kind = EffectStop ∧ e.notice.kind = NoticeLateReport ∧ e.notice.to = s.owner) :
    Invalidated s (refuseSpent (emit { s, effects := [] } e).2 r code words) := by
  refine ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl⟩, _, ?_, Or.inr ⟨{ e with id := s.lastEffect + 1 }, he, rfl⟩⟩
  rfl

/-- The rest of `late` once `left` is false: `T` stopped at the step `r`'s claim ran and did not report. -/
abbrev lateRest (s : State) (r : Report) : Bool :=
  (Case.task s r).state == TaskStopped && stoodAt (Case.task s r) == Case.reported s r &&
    stepOfRole (Case.task s r) r.role == (Case.task s r).«at» && isStepPlace (Case.task s r) (Case.task s r).«at» &&
    ranUnreported (Case.row s r) (Case.entry s r) r.claim

theorem late_iff {s : State} {r : Report} : Late s r ↔ ¬ Current s r ∧ ¬ Left s r ∧ lateRest s r = true := by
  simp only [Late, lateRest, Bool.and_eq_true, beq_iff_eq, and_assoc]

theorem current_false {s : State} {r : Report} (h : ¬ Current s r) :
    (Case.reported s r == Case.stands s r &&
      (Case.stands s r != StepPhase || runsAt s.tasks StepPhase r.role)) = false :=
  Bool.eq_false_iff.mpr fun h' => h (by
    simp only [Bool.and_eq_true, beq_iff_eq, Bool.or_eq_true, bne_iff_ne] at h'
    exact h')

theorem returnBool {s : State} {r : Report} (h : ReturnRefused s r) :
    r.returnTo > 0 ∧ (returnRefusal s.issue (Case.task s r) (site s r) (Case.reported s r) r.returnTo != "") = true :=
  ⟨h.1, by simpa only [bne_iff_ne] using h.2⟩

theorem returnBool_not {s : State} {r : Report} (h : ¬ ReturnRefused s r) :
    r.returnTo > 0 → (returnRefusal s.issue (Case.task s r) (site s r) (Case.reported s r) r.returnTo != "") = false :=
  fun hp => by simpa only [bne_eq_false_iff_eq] using Classical.byContradiction fun hw => h ⟨hp, hw⟩

/-- Past rule 8, a refusal of rules 10 to 16, the first of them that answers in the copy's order. -/
theorem invalid_later {s : State} {t : Core.Time} {r : Report} (hJ : Judged s r) (hRL : RefusedLater s r) :
    Invalidated s (report s t r) := by
  obtain ⟨f1, f2, f3, f4, f5, f6, f7⟩ := hJ.1.1.bools
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fe := hJ.entry_bools
  by_cases hA : ¬ Current s r ∧ ¬ Left s r ∧ ¬ Late s r
  · obtain ⟨hc, hlf, hlt⟩ := hA
    have hrest : lateRest s r = false := Bool.eq_false_iff.mpr fun h => hlt (late_iff.mpr ⟨hc, hlf, h⟩)
    simp only [report, f1, f2, f3, f4, f5, f6, f7, current_false hc, Bool.eq_false_iff.mpr hlf, hrest,
      Bool.false_eq_true, Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and,
      Bool.and_false, ↓reduceIte, Id.run_pure]
    rw [ite_worker fw1 fw2, ite_entry fe]
    exact inv_spent _ _ _ _
  have hA' : Current s r ∨ Left s r ∨ Late s r := Classical.byContradiction fun h =>
    hA ⟨fun c => h (Or.inl c), fun l => h (Or.inr (Or.inl l)), fun l => h (Or.inr (Or.inr l))⟩
  by_cases hl : s.lingers = true
  · by_cases hc : Current s r
    · simp only [report, f1, f2, f3, f4, f5, f6, f7, hc.bool, hl, Bool.false_eq_true, Bool.not_true,
        Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and, Bool.and_false, ↓reduceIte, Id.run_pure]
      rw [ite_worker fw1 fw2, ite_entry fe]
      exact inv_spent _ _ _ _
    · by_cases hlf : Left s r
      · have hlf' : leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true := hlf
        simp only [report, f1, f2, f3, f4, f5, f6, f7, current_false hc, hlf', hl, Bool.false_eq_true,
          Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and, Bool.and_false, ↓reduceIte,
          Id.run_pure]
        rw [ite_worker fw1 fw2, ite_entry fe]
        exact inv_spent _ _ _ _
      · have hrest := (late_iff.mp ((hA'.resolve_left hc).resolve_left hlf)).2.2
        simp only [report, f1, f2, f3, f4, f5, f6, f7, current_false hc, Bool.eq_false_iff.mpr hlf, hrest, hl,
          Bool.false_eq_true, Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and,
          Bool.and_false, ↓reduceIte, Id.run_pure]
        rw [ite_worker fw1 fw2, ite_entry fe]
        exact inv_spent _ _ _ _
  have hl' : s.lingers = false := Bool.eq_false_iff.mpr hl
  by_cases hLt : Late s r
  · obtain ⟨hc, hlf, hrest⟩ := late_iff.mp hLt
    simp only [report, f1, f2, f3, f4, f5, f6, f7, current_false hc, Bool.eq_false_iff.mpr hlf, hrest, hl',
      Bool.false_eq_true, Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and,
      Bool.and_false, ↓reduceIte, Id.run_pure]
    rw [ite_worker fw1 fw2, ite_entry fe]
    exact inv_late _ _ _ _ _ ⟨rfl, rfl, rfl⟩
  have hRL' : ReturnRefused s r ∨ FailedTasksUnexpected s r ∨ BodyMismatch s r ∨ RatingMismatch s r := by
    rcases hRL with h | h | h | h
    · exact absurd h hA
    · exact absurd h hl
    · exact absurd h hLt
    · exact h
  have hBody : BodyMismatch s r →
      ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role &&
        r.body == "") = true ∨
      (!((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role) &&
        r.body != "") = true := by
    rintro (⟨hT, hb⟩ | ⟨hT, hb⟩)
    · exact Or.inl (by rw [takes_bool.mpr hT]; simpa only [Bool.true_and, beq_iff_eq] using hb)
    · exact Or.inr (by rw [takes_false hT]; simpa only [Bool.not_false, Bool.true_and, bne_iff_ne] using hb)
  have hBodyN : ¬ BodyMismatch s r →
      ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role &&
        r.body == "") = false ∧
      (!((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role) &&
        r.body != "") = false := by
    intro hb
    by_cases hT : Takes s r
    · rw [takes_bool.mpr hT]
      have : r.body ≠ "" := fun h => hb (Or.inl ⟨hT, h⟩)
      simp only [Bool.true_and, beq_eq_false_iff_ne.mpr this, Bool.not_true, Bool.false_and, and_self]
    · rw [takes_false hT]
      have : r.body = "" := Classical.byContradiction fun h => hb (Or.inr ⟨hT, h⟩)
      simp only [this, Bool.false_and, bne_self_eq_false, Bool.and_false, and_self]
  by_cases hc : Current s r
  · have hsite : site s r = (Case.task s r).«at» := by simp only [site, hc, ↓reduceIte]
    by_cases hRet : ReturnRefused s r
    · obtain ⟨hp, hw⟩ := returnBool hRet
      rw [hsite] at hw
      simp only [report, f1, f2, f3, f4, f5, f6, f7, hc.bool, hl', hp, hw, Bool.false_eq_true, Bool.not_true,
        Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and, Bool.and_false, ↓reduceIte, Id.run_pure]
      rw [ite_worker fw1 fw2, ite_entry fe]
      exact inv_spent _ _ _ _
    have hw := returnBool_not hRet
    rw [hsite] at hw
    have hft : FailedTasksUnexpected s r ↔
        (decide (r.failedTasks.length > 0) && !(s.attests && isStepPlace (Case.task s r) (Case.task s r).«at»)) =
          true := by
      unfold FailedTasksUnexpected
      cases ha : s.attests <;> cases hi : isStepPlace (Case.task s r) (Case.task s r).«at» <;>
        simp [hc, List.length_pos_iff]
    by_cases hFT : FailedTasksUnexpected s r
    · simp only [report, f1, f2, f3, f4, f5, f6, f7, hc.bool, hl', hft.mp hFT, Bool.false_eq_true, Bool.not_true,
        Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and, Bool.and_false, ↓reduceIte, Id.run_pure]
      rw [ite_worker fw1 fw2, ite_entry fe, ite_return hw]
      exact inv_refuse _ _ _ _
    have hftN := Bool.eq_false_iff.mpr fun h => hFT (hft.mpr h)
    by_cases hB : BodyMismatch s r
    · rcases hBody hB with hb | hb
      · simp only [report, f1, f2, f3, f4, f5, f6, f7, hc.bool, hl', hftN, hb, Bool.false_eq_true, Bool.not_true,
          Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and, Bool.and_false, ↓reduceIte, Id.run_pure]
        rw [ite_worker fw1 fw2, ite_entry fe, ite_return hw]
        exact inv_refuse _ _ _ _
      · have hb1 : ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role &&
            r.body == "") = false := by
          simp only [Bool.and_eq_true, Bool.not_eq_true'] at hb
          rw [hb.1]
          rfl
        simp only [report, f1, f2, f3, f4, f5, f6, f7, hc.bool, hl', hftN, hb1, hb, Bool.false_eq_true,
          Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and, Bool.and_false, ↓reduceIte,
          Id.run_pure]
        rw [ite_worker fw1 fw2, ite_entry fe, ite_return hw]
        exact inv_refuse _ _ _ _
    obtain ⟨hb1, hb2⟩ := hBodyN hB
    have hRat : RatingMismatch s r := ((hRL'.resolve_left hRet).resolve_left hFT).resolve_left hB
    rcases hRat with ⟨⟨-, hR⟩, h0, hm⟩ | ⟨hE, h0⟩
    · have hRb : (Case.stands s r == Retro) = true := beq_iff_eq.mpr hR
      simp only [report, f1, f2, f3, f4, f5, f6, f7, hc.bool, hl', hftN, hb1, hb2, hRb, beq_iff_eq.mpr h0, hm,
        Bool.false_eq_true, Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and,
        Bool.and_false, ↓reduceIte, Id.run_pure]
      rw [ite_worker fw1 fw2, ite_entry fe, ite_return hw]
      exact inv_refuse _ _ _ _
    · have hRb : (Case.stands s r == Retro) = false := beq_eq_false_iff_ne.mpr fun h => hE ⟨hc, h⟩
      simp only [report, f1, f2, f3, f4, f5, f6, f7, hc.bool, hl', hftN, hb1, hb2, hRb, bne_iff_ne.mpr h0,
        Bool.false_eq_true, Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and,
        Bool.and_false, ↓reduceIte, Id.run_pure]
      rw [ite_worker fw1 fw2, ite_entry fe, ite_return hw]
      exact inv_refuse _ _ _ _
  · have hlf : leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true :=
      (hA'.resolve_left hc).resolve_right hLt
    have hsite : site s r = stepOfRole (Case.task s r) r.role := by simp only [site, hc, ↓reduceIte]
    by_cases hRet : ReturnRefused s r
    · obtain ⟨hp, hw⟩ := returnBool hRet
      rw [hsite] at hw
      simp only [report, f1, f2, f3, f4, f5, f6, f7, current_false hc, hlf, hl', hp, hw, Bool.false_eq_true,
        Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and, Bool.and_false, ↓reduceIte,
        Id.run_pure]
      rw [ite_worker fw1 fw2, ite_entry fe]
      exact inv_spent _ _ _ _
    have hw := returnBool_not hRet
    rw [hsite] at hw
    have hft : FailedTasksUnexpected s r ↔ decide (r.failedTasks.length > 0) = true := by
      simp only [FailedTasksUnexpected, decide_eq_true_eq, List.length_pos_iff]
      exact ⟨fun h => h.1, fun h => ⟨h, fun h' => hc h'.1⟩⟩
    by_cases hFT : FailedTasksUnexpected s r
    · simp only [report, f1, f2, f3, f4, f5, f6, f7, current_false hc, hlf, hl', hft.mp hFT, Bool.false_eq_true,
        Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and, Bool.and_false, ↓reduceIte,
        Id.run_pure]
      rw [ite_worker fw1 fw2, ite_entry fe, ite_return hw]
      exact inv_refuse _ _ _ _
    have hftN := Bool.eq_false_iff.mpr fun h => hFT (hft.mpr h)
    by_cases hB : BodyMismatch s r
    · rcases hBody hB with hb | hb
      · simp only [report, f1, f2, f3, f4, f5, f6, f7, current_false hc, hlf, hl', hftN, hb, Bool.false_eq_true,
          Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and, Bool.and_false, ↓reduceIte,
          Id.run_pure]
        rw [ite_worker fw1 fw2, ite_entry fe, ite_return hw]
        exact inv_refuse _ _ _ _
      · have hb1 : ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role &&
            r.body == "") = false := by
          simp only [Bool.and_eq_true, Bool.not_eq_true'] at hb
          rw [hb.1]
          rfl
        simp only [report, f1, f2, f3, f4, f5, f6, f7, current_false hc, hlf, hl', hftN, hb1, hb,
          Bool.false_eq_true, Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and,
          Bool.and_false, ↓reduceIte, Id.run_pure]
        rw [ite_worker fw1 fw2, ite_entry fe, ite_return hw]
        exact inv_refuse _ _ _ _
    obtain ⟨hb1, hb2⟩ := hBodyN hB
    have hRat : RatingMismatch s r := ((hRL'.resolve_left hRet).resolve_left hFT).resolve_left hB
    rcases hRat with ⟨⟨hc', -⟩, -⟩ | ⟨-, h0⟩
    · exact absurd hc' hc
    · simp only [report, f1, f2, f3, f4, f5, f6, f7, current_false hc, hlf, hl', hftN, hb1, hb2, bne_iff_ne.mpr h0,
        Bool.false_eq_true, Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and,
        Bool.and_false, ↓reduceIte, Id.run_pure]
      rw [ite_worker fw1 fw2, ite_entry fe, ite_return hw]
      exact inv_refuse _ _ _ _

theorem invalid {s : State} {t : Core.Time} {r : Report} (h : Invalid s r) : Invalidated s (report s t r) := by
  rcases h with ⟨h1, h2, h3⟩ | ⟨⟨h1, h2, h3⟩, hg1, hg2, hx⟩ | ⟨hJ, hRL⟩
  · simp only [report, h1, beq_eq_false_iff_ne.mpr h2, beq_iff_eq.mpr h3, Bool.false_eq_true, ↓reduceIte,
      Id.run_pure]
    exact inv_refuse _ _ _ _
  · have hg : (r.serving != s.generation || r.generation != s.generation) = false := by
      simp only [hg1, hg2, bne_self_eq_false, Bool.or_self]
    by_cases ha : r.role = Architect
    · simp only [report, h1, beq_eq_false_iff_ne.mpr h2, beq_eq_false_iff_ne.mpr h3, hg, beq_iff_eq.mpr ha,
        Bool.false_eq_true, ↓reduceIte, Id.run_pure]
      exact inv_spent _ _ _ _
    by_cases hf : (taskIndex s.tasks r.task).2 = true
    · have hp : ((Case.task s r).state == TaskPassed) = true := by
        rcases hx with hx | hx | hx
        · exact absurd hx ha
        · exact absurd hf (by rw [hx]; decide)
        · exact beq_iff_eq.mpr hx
      simp only [report, h1, beq_eq_false_iff_ne.mpr h2, beq_eq_false_iff_ne.mpr h3, hg, beq_eq_false_iff_ne.mpr ha,
        hf, hp, Bool.not_true, Bool.false_eq_true, ↓reduceIte, Id.run_pure]
      exact inv_spent _ _ _ _
    · simp only [report, h1, beq_eq_false_iff_ne.mpr h2, beq_eq_false_iff_ne.mpr h3, hg, beq_eq_false_iff_ne.mpr ha,
        Bool.eq_false_iff.mpr hf, Bool.not_false, Bool.false_eq_true, ↓reduceIte, Id.run_pure]
      exact inv_spent _ _ _ _
  · exact invalid_later hJ hRL

/-! ### The theorem -/

theorem Valid.judged {s : State} {r : Report} (h : Valid s r) : Judged s r ∧ ¬ RefusedLater s r ∧ Current s r := by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8⟩ := h
  have hA : (appliedOf s.applied r.key).2 = false := by
    cases ha : (appliedOf s.applied r.key).2
    · rfl
    · exfalso
      by_cases hb : (appliedOf s.applied r.key).1.report = r.body
      · exact h1 ⟨ha, hb⟩
      · exact h2 (Or.inl ⟨ha, hb⟩)
  have hk : r.write ≠ WriteKeyReused := fun hw => h2 (Or.inr ⟨hA, hw⟩)
  have hfl : r.write ≠ WriteFailed := fun hw => h7 (Or.inl ⟨hA, hk, hw⟩)
  have hF : Fresh s r := ⟨hA, hk, hfl⟩
  have hg1 : r.serving = s.generation := Classical.byContradiction fun hs => h3 ⟨hF, Or.inl hs⟩
  have hg2 : r.generation = s.generation := Classical.byContradiction fun hs => h3 ⟨hF, Or.inr hs⟩
  have hR : r.role ≠ Architect := fun ha => h7 (Or.inr (Or.inl ⟨hF, hg1, hg2, Or.inl ha⟩))
  have hT : (taskIndex s.tasks r.task).2 = true := by
    cases hf : (taskIndex s.tasks r.task).2
    · exact absurd (Or.inr (Or.inl ⟨hF, hg1, hg2, Or.inr (Or.inl hf)⟩)) h7
    · rfl
  have hP : (Case.task s r).state ≠ TaskPassed := fun hp =>
    h7 (Or.inr (Or.inl ⟨hF, hg1, hg2, Or.inr (Or.inr hp)⟩))
  have hO : OfTask s r := ⟨hF, hg1, hg2, hR, hT, hP⟩
  have hW : OfTheWorker s r := ⟨hO, Classical.byContradiction fun hw => by
    simp only [not_or] at hw
    exact h4 ⟨hO, hw.1, hw.2.1, hw.2.2⟩⟩
  have hJ : Judged s r := ⟨hW, h5, h6⟩
  exact ⟨hJ, fun hr => h7 (Or.inr (Or.inr ⟨hJ, hr⟩)), h8⟩

theorem refuse_outcome (s : State) (status : Int64) (code words : String) :
    Unchanged s (refuse { s, effects := [] } status code words).1 ∧
    (refuse { s, effects := [] } status code words).1.applied = s.applied ∧
    Refuses code (refuse { s, effects := [] } status code words).2 :=
  ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl, _, rfl, rfl, rfl⟩

theorem behind {s : State} {t : Core.Time} {r : Report} (h : StaleEntryBehind s r) :
    BehindOutcome s r (report s t r).1 (report s t r).2 := by
  obtain ⟨w, hw⟩ := report_behind (t := t) h
  rw [hw]
  unfold BehindOutcome
  cases ho : owes s.owed r.claim (Case.entry s r) <;>
    simp [ho, owe_eq, refuse_eq, owedEffects, Refuses]

/--
INFRA-6532 R9 over the copy's step: clauses 1 to 8 of this module's documentation. The workflow core
reads no `Limits`, so this holds for every `Limits` of the composed step.
-/
theorem valid_report_advances : ValidReportAdvances step := by
  intro s t r
  simp only [step_report]
  refine ⟨report_appliedSame, fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_, behind, invalid,
    fun hv hp => ?_, fun hv hf => ?_⟩
  · rw [report_changedRetry h]
    exact refuse_outcome _ _ _ _
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]
    exact ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl, _, rfl, rfl, rfl⟩
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    exact refuse_outcome _ _ _ _
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    exact ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl, _, rfl, rfl⟩
  · obtain ⟨hJ, hR, hC⟩ := hv.judged
    exact advances hJ hR hC hp
  · obtain ⟨hJ, hR, hC⟩ := hv.judged
    exact returns hJ hR hC hf

/-! ## v-live-n3's workflow cases -/

open Witness in
/--
A failed step with no implementing step before it stops its task: the owner is told (`stop`,
task-stopped, task `b` at place 1) and the stop's notice obligation is opened (kind `notice`, the
owner's, `NoticeBound`, episode the stop's id).
-/
theorem n3_failed_report_stops_and_opens_notice :
    (step auditing (NewReport 200 (auditor VerdictFail))).1.tasks =
      auditing.tasks.map ({ · with state := TaskStopped,
                                    stoppedReason := unreturnedReason 1 "auditor" }) ∧
    (step auditing (NewReport 200 (auditor VerdictFail))).2 =
      [{ (default : Effect) with
         id := 1, kind := EffectStop,
         notice := { (default : Notice) with
           to := "L-1/architect", kind := NoticeTaskStopped, task := "b", place := 1,
           why := stoppedSentence "L-7" "b" (unreturnedReason 1 "auditor") } },
       { (default : Effect) with
         id := 2, kind := EffectOpen,
         «open» := { kind := ObligationNotice, subject := "L-7/b", episode := 1, owner := "L-1/architect",
                     workLimit := Core.NoticeBound, «until» := 0 } }] := by
  decide

open Witness in
/-- A tester's pass moves its task on; the same report again, at any later time, changes nothing. -/
theorem n3_applied_retry_changes_nothing :
    (step (at_ 3) (NewReport 200 (tester VerdictPass))).1 ≠ at_ 3 ∧
    step (step (at_ 3) (NewReport 200 (tester VerdictPass))).1 (NewReport 300 (tester VerdictPass)) =
      ((step (at_ 3) (NewReport 200 (tester VerdictPass))).1, []) ∧
    step (step (at_ 3) (NewReport 200 (tester VerdictPass))).1 (NewReport 400 (tester VerdictPass)) =
      ((step (at_ 3) (NewReport 200 (tester VerdictPass))).1, []) := by
  decide

/-! ## The axioms check: `lake build` fails when a theorem rests on any other axiom -/

/-- info: 'Workflow.valid_report_advances' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid_report_advances
/-- info: 'Workflow.valid_report_advances_coverage_1' depends on axioms: [propext] -/
#guard_msgs in #print axioms valid_report_advances_coverage_1
/-- info: 'Workflow.valid_report_advances_coverage_2' depends on axioms: [propext] -/
#guard_msgs in #print axioms valid_report_advances_coverage_2
/-- info: 'Workflow.valid_report_advances_coverage_3' depends on axioms: [propext] -/
#guard_msgs in #print axioms valid_report_advances_coverage_3
/--
info: 'Workflow.valid_report_advances_coverage_4' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_4
/--
info: 'Workflow.valid_report_advances_coverage_5a' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_5a
/--
info: 'Workflow.valid_report_advances_coverage_5b' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_5b
/--
info: 'Workflow.valid_report_advances_coverage_6' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_6
/--
info: 'Workflow.valid_report_advances_coverage_7' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_7
/--
info: 'Workflow.valid_report_advances_coverage_8' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms valid_report_advances_coverage_8
/--
info: 'Workflow.n3_failed_report_stops_and_opens_notice' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms n3_failed_report_stops_and_opens_notice
/--
info: 'Workflow.n3_applied_retry_changes_nothing' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms n3_applied_retry_changes_nothing

end Workflow
