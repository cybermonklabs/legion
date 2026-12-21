import Cores.Workflow.ProofsBase
import Cores.Workflow.AttestRules
import Cores.Workflow.Rows.Inputs

/-!
# Work that merged to main is never sent back: what one step must keep

INFRA-3570's spec at v129, R7 (line 72): a done task returns when a step that attests it fails and names it (R24). A
task whose work is already on main does not return: it merged by itself (R12), or a person merged it outside Legion's
merge. A current tester or reviewer failure, not late, that names such a task stands: the record and the step's report
keep it, the issue records a defect naming each such task and holding the report, and where every task it names is on
main, the step's own task goes on as after a pass. A failure that also names work not on main returns that work. R24:
"A task whose work is already on main ... does not return (R7)", and "A merge into another issue's branch is no merge of
the task's work". R17: "The record of a step that attests names each task that it attested and each task that it
failed". R13: "The retro moves no work back", and "A forward merge of main after that step moves no work back".

The copy reads "its work is already on main" as `onMain` (`Attest.lean`, LEGION's decisions of 2026-12-17 23:45Z and
2026-12-18 00:51Z): its own pull request merged, and not into another issue's branch (`onMainByOwnPullRequest`), or its
last passed head an ancestor of the head of the issue's base branch (`passedHeadOnMain`, the loader's ancestry read: a
person merged it outside Legion's merge). The guarantee pins what "sent back" changes of such a task, and no more, since
the spec lets a merged task go forward (its merge moves it to verifying, R7) and close:

- its place (`«at»`): no step returns it to an earlier place;
- its count of returns (`pass`): a return is what the copy counts there (`returnInput`, `returnWork`, `rejoinAttester`
  each raise it), and the spec counts the returns of each task (R7);
- its pass (`stepsPassed`: passed, verifying or done): a return of a passed task takes its pass (R24, "revokes the
  attestation of that step ... also on one that already passed or is done");
- its done state (`isDone`, and `TaskDone` itself);
- its id and its own pull request's merge (`pullState`, `pullMergedIntoIssueBase`): a step neither moves the task to
  another index nor forgets that its own pull request merged;
- the loader's ancestry fact (`passedHeadOnMain`), which the loader computes at the task's passed head (WF-OM1): true
  after the step only where it was true before at the same passed head, and falling only for a task the input does not
  hold passed. A task passed again at a new head holds work its old head did not, so the copy drops its fact there
  (`passAttested`, ProgressProof's control_flag_outlives_head, INFRA-6532), and the place, count, pass and done state
  are then kept only while its work stays on main (`onMain` of the output). A task's work leaves main only that way,
  and never comes back within a step, so the guarantee composes over a run.

One move is not a return (LEGION 2026-12-18 20:16Z, on main's engine, `workflow/attestation.go:672-677` at 3161ca6b,
and (20) of 16:54Z: a settle's rejoin is no return): the settle's rejoin of an attester (`rejoinAttester`), also where
its own work is on main: where its join went stale (20:16Z), and where it waits for its attestation and its work was
rejected or its join is stale (LEGION 2026-12-19 02:28:59Z, main's `workflow/attestation.go:719` at 6ad3bb3e). It runs
the task's attesting step again: back at its first attesting place, running, waiting for the join of its next attempt,
its count raised (`rejoinedTask`). A task that implements nothing holds no work of its own to send back: the rejoin
keeps its id, its own pull request's merge (`pullState`, `pullMergedIntoIssueBase`), the loader's fact
`passedHeadOnMain` and its passed head (`passedHead`).
`NoneSentBack` reads each task on main in a step's input as not sent back (`NotSentBack`), or, where it implements
nothing, as not sent back from its rejoin (`RejoinedNotBack`); a task on main that implements anything keeps its count,
place and pass as before.

`MergedFailureStands` is R7's taking of a failure of work on main: a current report the copy takes, not a late review,
whose failure names only tasks whose work is on main (`reportedFailureNames`, the names `report` reads), stands: its
key applied, its row and evidence holding the fail, one defect of each named task, and the step's task gone on as
after a pass. It reads two loader contracts, rows and evidence sorted and unique by key (`SortedUniqueRows`,
`SortedUniqueEvidence`), without which the report cannot read back what it wrote.

`StepMergedNeverBack` holds both over every event, from every state whose tasks meet the rows' contract
(`Rows.Contract`: distinct ids, implementing steps at step places, lines shorter than `2 ^ 62` steps), the one input
contract the guarantee reads. `RunMergedNeverBack` is the guarantee from the start of every run of events to its end
(`RunNotBack`: not sent back, or, for a task that implements nothing, not sent back from its rejoins); a step keeps the
tasks' ids and lines, so the contract of the run's first state holds of every state after it. The copy's `step` meets
both (`MergedNeverBackStep.lean`).
-/

namespace Workflow.MergedNeverBack

open Workflow

/-- `T'`, a step's output of the input's task `T`, is not sent back: the same task and own pull request's merge; the
ancestry fact true only where `T` held it at the same passed head, and falling only for a task `T` does not hold
passed; and while its work is on main (`onMain T'`), no return counted, no earlier place, its pass and its done state
kept. Its own pull request's merge is kept, and a passed task keeps its fact, so that last condition binds only a task
on main by its ancestry fact alone that `T` does not hold passed and whose fact fell. -/
def NotSentBack (T T' : Task) : Prop :=
  T'.id = T.id ∧ T'.pullState = T.pullState ∧ T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase ∧
    (T'.passedHeadOnMain = true → T.passedHeadOnMain = true ∧ T'.passedHead = T.passedHead) ∧
    (T.passedHeadOnMain = true → T'.passedHeadOnMain = false → stepsPassed T = false) ∧
    (onMain T' = true → T'.pass = T.pass ∧ T.«at» ≤ T'.«at» ∧
      (stepsPassed T = true → stepsPassed T' = true) ∧ (isDone T = true → isDone T' = true) ∧
      (T.state = TaskDone → T'.state = TaskDone))

instance (T T' : Task) : Decidable (NotSentBack T T') := by unfold NotSentBack; infer_instance

/-- doc.go lines 654-656, the settle's rejoin of `T` (`rejoinAttester`): back at its first attesting place, running,
waiting for the join of its next attempt, its count raised; every other field kept, its id, its own pull request's
merge, `passedHeadOnMain` and `passedHead` among them. -/
def rejoinedTask (T : Task) : Task :=
  { T with «at» := firstAttesting T, state := TaskRunning, wait := WaitJoin, pass := T.pass + 1,
           joinAttempt := T.joinAttempt + 1 }

/-- `T'`, a step's output of the input's task `T` that implements nothing, is not sent back from `T`'s rejoin (LEGION
2026-12-18 20:16Z, and 2026-12-19 02:28:59Z for the rejoin of a task waiting for its attestation): the rejoin is the one
move back, and nothing sends it back from there. -/
def RejoinedNotBack (T T' : Task) : Prop :=
  implements T = false ∧ NotSentBack (rejoinedTask T) T'

instance (T T' : Task) : Decidable (RejoinedNotBack T T') := by unfold RejoinedNotBack; infer_instance

/-- No task whose work is on main in the input `s` (`onMain`) is sent back in the output `out`: it is not sent back,
or it implements nothing and is not sent back from its rejoin. -/
def NoneSentBack (s : State) (out : State × List Effect) : Prop :=
  ∀ j < s.tasks.length, onMain (s.tasks.getD j default) = true →
    NotSentBack (s.tasks.getD j default) (out.1.tasks.getD j default) ∨
      RejoinedNotBack (s.tasks.getD j default) (out.1.tasks.getD j default)

instance (s : State) (out : State × List Effect) : Decidable (NoneSentBack s out) := by
  unfold NoneSentBack; infer_instance

/-- The loader's row ordering and unique key contract: rows are strictly ordered by task, place and role. The report
inserts by binary search and reads the first matching key, so both properties are needed to read the row it wrote. -/
def SortedUniqueRows (s : State) : Prop :=
  s.rows.Pairwise fun a b =>
    ((compare a.task b.task).then ((compare a.place b.place).then (compare a.role b.role))) = .lt

instance (s : State) : Decidable (SortedUniqueRows s) := by
  unfold SortedUniqueRows
  infer_instance

/-- The loader supplies attestation rows strictly ordered and unique by task, attester and position. -/
def SortedUniqueEvidence (s : State) : Prop :=
  s.evidence.Pairwise fun a b =>
    ((compare a.task b.task).then ((compare a.attester b.attester).then (compare a.position b.position))) = .lt

instance (s : State) : Decidable (SortedUniqueEvidence s) := by
  unfold SortedUniqueEvidence
  infer_instance

/-- The completed row as `namedFailed` reads it: the row of the report's role at its place, with the report's verdict
and failed tasks. -/
def reportedFailureRow (s : State) (r : Report) : Row :=
  { Case.row s r with verdict := r.verdict, failedTasks := r.failedTasks }

/-- The tasks the report's failure names, as `report` reads them: `namedFailed` of the step's task and the completed
row, in the two branches that read it (a test or step that fails, and a review). Unlike rule 14c's `failureNames`, it
names the step's own task where its step attests no inputs. -/
def reportedFailureNames (s : State) (r : Report) : List String :=
  if ((Case.stands s r == Testing || Case.stands s r == StepPhase) && r.verdict == VerdictFail ||
      Case.stands s r == Reviewing) = true then
    namedFailed s (Case.task s r) (reportedFailureRow s r)
  else []

/-- The row payload and deferred-review write do not change what `namedFailed` reads. -/
theorem namedFailed_writtenRow (s : State) (t : Task) (row : Row) (r : Report) (at_ : Core.Time)
    (reviews : List ReviewRead) (deferred : DeferredStuck) :
    namedFailed s t { row with
      claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary, record := r.record,
      version := r.version, report := r.body, session := r.session, completed := at_, failedTasks := r.failedTasks,
      reviews, decision.deferred := deferred, reportKey := "", mainFailureRecorded := false,
      mainFailureNoRun := false, mainFailureEntry := 0, mainFailureAttempt := 0 } =
    namedFailed s t { row with verdict := r.verdict, failedTasks := r.failedTasks } := by
  rfl

/-- info: 'Workflow.MergedNeverBack.namedFailed_writtenRow' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms namedFailed_writtenRow

/-- The evidence of the named task `id` once the report stands: on a step that attests `id`, the fail the report keeps,
unless the input held a newer attempt or entry of that attester's evidence there, which `putAttestation` keeps. -/
def FailEvidenceKept (s : State) (r : Report) (out : State) (id : String) : Prop :=
  let T := Case.task s r
  id ∈ attestedInputs s T T.«at» →
    let old := evidenceOf s.evidence id T.id T.«at»
    (old.2 = true ∧ ((compare T.joinAttempt old.1.attempt).then (compare (Case.entry s r).entry old.1.entry)) = .lt →
      evidenceOf out.evidence id T.id T.«at» = old) ∧
    (¬ (old.2 = true ∧ ((compare T.joinAttempt old.1.attempt).then (compare (Case.entry s r).entry old.1.entry)) = .lt) →
      (evidenceOf out.evidence id T.id T.«at»).2 = true ∧
      (evidenceOf out.evidence id T.id T.«at»).1.verdict = VerdictFail ∧
      (evidenceOf out.evidence id T.id T.«at»).1.readHead = r.commit ∧
      (evidenceOf out.evidence id T.id T.«at»).1.report = r.record)

/-- The task `T` goes on to `M` as after a pass: no return counted, no earlier place, and past its step, waiting for its
attestation at it, or with every step passed. -/
def GoesOnAsPass (T M : Task) : Prop :=
  M.pass = T.pass ∧ T.«at» ≤ M.«at» ∧ (T.«at» < M.«at» ∨ M.wait = WaitAttestation ∨ stepsPassed M = true)

instance (T M : Task) : Decidable (GoesOnAsPass T M) := by unfold GoesOnAsPass; infer_instance

/-- R7 at INFRA-3570's spec v129 (line 72): a current report the copy takes, which is not a late review, whose failure
names tasks (`reportedFailureNames`, what `report` reads: the inputs an attesting step fails, or the step's own task
where its step attests nothing) each of whose work is already on main (`onMain`), stands. It applies to a report that is
otherwise admissible (`Taken`); a report refused by another rule is outside it. It reads two loader contracts the report
needs to read back what it wrote: rows and evidence sorted and unique by key (`SortedUniqueRows`,
`SortedUniqueEvidence`). Then:
(a) the failure stands: no refusal, the report's key applied, its row holding its verdict, record and report and the
mark of the failure recorded as defects (`mainFailureRecorded`), and the fail of each attested named task in the
evidence (`FailEvidenceKept`);
(b) each named task has exactly one defect recorded, of the report's role, at the head `defectHead` gives (the report's
commit, or, where the report names none, which the contract lets a tester's and a reviewer's completion do, the head
of that task's work on main the state records, `onMainHead`: a defect names a full commit ID), holding the report's words,
whose source is the step's run: its entry where `entryRun` finds a run of the step, and otherwise entry 0, the defect
marked `noRun` and its words saying no run of the step was open (`Witnesses/MergedFailureEvidence`'s
`missing_source_run_taken`);
(c) the step's task goes on as after a pass (`GoesOnAsPass`): no return counted, no earlier place, past its step or
waiting for its attestation at it; or, where it implements nothing, the settle's rejoin of the task as that move left
it (`M`), for a join that, as the move left it, is no longer current against the report's tasks, as the settle rejoins
a pass of that step (`Witnesses/MergedFailureEvidence`'s `stale_join_control` and `moved_join_control`, where the move's
own joined head makes the join stale and a pass gives the same task). Where the move leaves the join current, the first
disjunct is the whole of clause (c). And the end of its run, where the step emits one, failed and returning nowhere. -/
def MergedFailureStands (s : State) (e : Event) (out : State × List Effect) : Prop :=
  e.kind = EventReport → Workflow.Taken s e.report → Workflow.Current s e.report → Case.late s e.report = false →
    SortedUniqueRows s → SortedUniqueEvidence s →
    reportedFailureNames s e.report ≠ [] →
    (∀ id ∈ reportedFailureNames s e.report, onMain (taskOf s.tasks id).1 = true) →
    let r := e.report
    let T := Case.task s r
    let T' := out.1.tasks.getD (Case.index s r) default
    let row := rowAt out.1.rows T.id (Case.place s r) r.role
    ((∀ f ∈ out.2, f.kind ≠ EffectRefuse) ∧
      out.1.applied = putApplied s.applied { key := r.key, report := r.body } ∧
      row.verdict = r.verdict ∧ row.record = r.record ∧ row.report = r.body ∧ row.mainFailureRecorded = true ∧
      ∀ id ∈ reportedFailureNames s r, FailEvidenceKept s r out.1 id) ∧
    (∀ id ∈ reportedFailureNames s r,
      (out.2.filter fun f => f.kind == EffectRecordDefect && f.defect.task == id).length = 1 ∧
      ∀ f ∈ out.2, f.kind = EffectRecordDefect → f.defect.task = id →
        f.defect.role = r.role ∧ f.defect.head = defectHead r.commit (taskOf s.tasks id).1 ∧ f.defect.sourceTask = T.id ∧
        f.defect.sourcePlace = T.«at» ∧ f.defect.sourceAttempt = T.joinAttempt ∧
        f.defect.noRun = !(entryRun s.runs T.id T.«at» r.role).2 ∧
        f.defect.sourceEntry =
          (if (entryRun s.runs T.id T.«at» r.role).2 = true then (entryRun s.runs T.id T.«at» r.role).1.entry else 0) ∧
        f.defect.why = mergedDefectWords s.issue T.id T.«at» r.role id r.summary r.record
          !(entryRun s.runs T.id T.«at» r.role).2) ∧
    ((GoesOnAsPass T T' ∨
        implements T = false ∧ ∃ M, GoesOnAsPass T M ∧ joinedCurrent s.tasks M = false ∧ T' = rejoinedTask M) ∧
      ∀ f ∈ out.2, f.kind = EffectEndStep → f.step.task = T.id → f.step.place = T.«at» →
        f.step.result = ResultFailed ∧ f.step.returnedTo = 0)

/-- The guarantee at one step. -/
def MergedNeverBack (s : State) (e : Event) (out : State × List Effect) : Prop :=
  NoneSentBack s out ∧ MergedFailureStands s e out

/-- Over every event, from every state whose tasks meet the rows' contract. -/
def StepMergedNeverBack (f : State → Event → State × List Effect) : Prop :=
  ∀ s e, Rows.Contract s → MergedNeverBack s e (f s e)

/-- The state a run of events leaves under `f`. -/
def runOf (f : State → Event → State × List Effect) (s : State) (es : List Event) : State :=
  es.foldl (fun x e => (f x e).1) s

/-- `T` rejoined `k` times. -/
def rejoinedN : Nat → Task → Task
  | 0, T => T
  | k + 1, T => rejoinedTask (rejoinedN k T)

/-- Over a run: `T'` is not sent back from `T` rejoined `k` times, none where `T` implements anything. -/
def RunNotBack (T T' : Task) : Prop :=
  ∃ k, (k = 0 ∨ implements T = false) ∧ NotSentBack (rejoinedN k T) T'

/-- Over every run from a state whose tasks meet the rows' contract: no task merged at the start is sent back at the
end, as `NotSentBack` reads it, but by the rejoins of a task that implements nothing. -/
def RunMergedNeverBack (f : State → Event → State × List Effect) : Prop :=
  ∀ s es, Rows.Contract s → ∀ j < s.tasks.length, onMain (s.tasks.getD j default) = true →
    RunNotBack (s.tasks.getD j default) ((runOf f s es).tasks.getD j default)

/-- The loader's ancestry fact is about the passed head it was read at (WF-OM1): a task of `s'` holds it only where the
same task of `s`, the state the loader read, held it, at the same passed head. Of a run's states this says that the
head the loader computed the fact at is the task's current passed head (ProgressProof's control_flag_outlives_head,
INFRA-6532). -/
def FlagAtLoadedHead (s s' : State) : Prop :=
  ∀ j, (s'.tasks.getD j default).passedHeadOnMain = true →
    (s.tasks.getD j default).passedHeadOnMain = true ∧
      (s'.tasks.getD j default).passedHead = (s.tasks.getD j default).passedHead

end Workflow.MergedNeverBack
