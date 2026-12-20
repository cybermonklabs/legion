import Cores.Workflow.Step

/-!
# The merge's gate and the settle of the attestations, as definitions over the copy

doc.go lines 562-569 (the merge's gate), 651-660 (the settle of the attestations) and 320-322 (the ancestry read).
This module holds the definitions those rules are written from, and reads nothing but the copy, so a statement about
a report's move (`Cores/Workflow/Proofs.lean`) and one about a settle (`Cores/Workflow/SettleAttest.lean`) read the
same gate. Their proofs stay in `SettleAttest.lean`, which keeps the names in the namespace they had, except the two
`Proofs.lean` reads the copy's gate by: `gate_iff` (the copy's `mergeAttested` lets a pass through exactly where
`GateOpensAt`) and `mergeAttested_reads` (its stepping is the rounds, then the task's ancestry read, wherever the gate
is read), with the lemmas they use, `growAttested_lastEffect`, `complete_lastEffect`, `queue_state` and `others_loop`,
each about the copy alone.

What stays there: every definition that reads a proof module, `MovesFrom`, `MovedOn`, `MovedStep`, `SettleStep`,
`SettleChain`, `AttestRule`, `Good`, `rejoinedFrom`, `LoopQ` and `Inv` (`Entry`, `AttestFrame`, `Same`, `told`,
`endStepOf`, `workedEnd`, `DoneOrSame`, `Frame`, `emitted`, `lastAfter` and `mootOf` are of `Proofs.lean`,
`ProofsBase.lean` and `ProofsSettle.lean`).
-/

namespace Workflow

namespace SettleAttest

/-! ## What the join readers read of a task -/

/-- The fields of a task the join readers read: its id, needs, line and heads, and whether its steps passed. -/
def view (u : Task) : String × List String × List LineStep × String × String × Bool :=
  (u.id, u.needs, u.line, u.passedHead, u.joinedHead, stepsPassed u)

/-! ## A task whose attestation is complete -/

/-- doc.go lines 565-569: a task's attestation is complete where its needs are done, its join is current, every
attester of it and of each input they co-read covered its inputs for it (an input passed, or, where it is not the task
the cover is read for and its work is on main, failed: `attesterCovered`), its join holds the head at which each input was
attested by an attester that does not read it, and its own head is current: a read of it stands for the inputs it needs
now (`readStands`, main's `ReadStands` at cybermonklabs/legion#9982's 22fa0ba1). -/
def AttestationComplete (s : State) (t : Task) : Prop :=
  inputsDone s.tasks t = true ∧ joinedCurrent s.tasks t = true ∧ taskAttested s t.id = true ∧
    attesterCovered s t t.id = true ∧ containsAttestationHeads s t = true ∧ passedHeadCurrent s t = true

instance (s : State) (t : Task) : Decidable (AttestationComplete s t) := by
  unfold AttestationComplete; infer_instance

/-- `T` made done where it passed and its attestation is complete in `s`. -/
def finished (s : State) (T : Task) : Task :=
  if T.state = TaskPassed ∧ AttestationComplete s T then { T with state := TaskDone, wait := "" } else T

/-! ## The rounds that make tasks done -/

/-- doc.go lines 651-652, one round: each task whose attestation is complete in the tasks `ts` (the rest of the state
`s`'s) is made done. -/
def roundOf (s : State) (ts : List Task) : List Task := ts.map (finished { s with tasks := ts })

/-- The tasks of `ts` that are done. -/
def doneCount (ts : List Task) : Nat := (ts.filter fun t => t.state == TaskDone).length

/-- The rounds repeated until a round makes none done, at most `n` of them. -/
def roundsOf (s : State) : Nat → List Task → List Task
  | 0, ts => ts
  | n + 1, ts => if doneCount (roundOf s ts) = doneCount ts then roundOf s ts else roundsOf s n (roundOf s ts)

/-- The tasks the settle of the attestations reads: `s`'s, after the rounds, one more than `s` has tasks, which is
as many as can each make one more task done. -/
def finishedTasks (s : State) : List Task := roundsOf s (s.tasks.length + 1) s.tasks

/-! ## The merge's gate -/

/-- doc.go lines 562-563: where `t`'s line merges and its place is its last step, with a place of its line after it,
the merge's gate is read. -/
def GateRead (t : Task) : Prop :=
  merges t = true ∧ isStepPlace t t.«at» = true ∧ isStepPlace t (t.«at» + 1) = false ∧
    t.«at» < Int64.ofNat t.line.length

instance (t : Task) : Decidable (GateRead t) := by unfold GateRead; infer_instance

/-- doc.go lines 565-568: the merge's gate opens where each task of the issue but `t` is done or stands as on main
(`inputDone`: its own pull request merged, LEGION's decision of 2026-12-16 22:42Z), and `t`'s own pull request merged to
main (`onMain`: `t` stands as merged at its gate, LEGION's decision of 2026-12-17 04:13Z, the spec's R7
and R24 at v104 and v105) or `t`'s attestation is complete: its own head is current, its needs are done, its join is
current, every attester of `t` and of each input they co-read covered its inputs, and its join holds the head at which
each input was attested by an attester that does not read `t` (`AttestationComplete`). -/
def GateOpen (s : State) (t : Task) : Prop :=
  (∀ u ∈ s.tasks, u.id ≠ t.id → inputDone u = true) ∧ (onMain t = true ∨ AttestationComplete s t)

instance (s : State) (t : Task) : Decidable (GateOpen s t) := by unfold GateOpen; infer_instance

/-- The gate of the task at index `j` read on the stepping `X`: doc.go line 569, "before it is read, each task whose
attestation is complete is made done", as `finishAttested` does round by round (`finishPass_tasks`). -/
def GateOpensAt (X : Stepping) (j : Nat) : Prop :=
  GateOpen (finishAttested X).s ((finishAttested X).s.tasks.getD j default)

instance (X : Stepping) (j : Nat) : Decidable (GateOpensAt X j) := by unfold GateOpensAt; infer_instance

/-! ## What a pass keeps of the state -/

/-- `b` holds the task `id`'s rows as `a` does. -/
def RowsOf (id : String) (a b : Stepping) : Prop := ∀ p r, rowOf b.s.rows id p r = rowOf a.s.rows id p r

/-- `a` is `s` but for its tasks, its told messages and its last effect id. -/
def Rest (s a : State) : Prop := ∃ T L, a = { s with tasks := a.tasks, told := T, lastEffect := L }

/-- `b` is `a` but for its tasks, its told messages and its last effect id. -/
def Keeps3 (a b : State) : Prop := b = { a with tasks := b.tasks, told := b.told, lastEffect := b.lastEffect }

/-- `b` is `a` but for its tasks, its told messages, its last effect id and the running agents' cache. -/
def Keeps4 (a b : State) : Prop :=
  b = { a with tasks := b.tasks, told := b.told, lastEffect := b.lastEffect, runningAgents := b.runningAgents }

/-- doc.go:47, 300-303 and 573-574: what the rounds that make done the tasks whose attestation is complete, and the
ancestry reads they ask, may write from `X` to `Y`: nothing but the tasks, the told messages, the last effect id and
the running agents' cache; every told message kept; and effects numbered one after another from `X`'s last, each the
read of a task's ancestry, or the head at which an input of a task's work passed its attestation, told to that task's
worker once (a told message of an input's head that `Y` holds and `X` did not). A frame: `RoundsWrite` states which
ones, whole, and meets it (`SettleAttest.roundsFrame_of_write`). -/
def RoundsFrame (X Y : Stepping) : Prop :=
  Keeps4 X.s Y.s ∧ Y.«at» = X.«at» ∧ (∀ T ∈ X.s.told, T ∈ Y.s.told) ∧
  ∃ l, Y.effects = X.effects ++ l ∧ Y.s.lastEffect = X.s.lastEffect + Int64.ofNat l.length ∧
    ∀ f ∈ l, f.kind = EffectReadInputs ∨
      f.kind = EffectTell ∧
        (∃ input source head, f.tell.why = inputHeadWords input X.s.issue "passed" head source f.tell.task) ∧
        ∃ T ∈ Y.s.told, T.kind = ToldInputHead ∧ T ∉ X.s.told

/-! ## What the rounds write -/

/-- doc.go:300-303 and 360-361, the tells of one round from `X`: for each task of `X` that implements and whose steps
passed, in task order, and each attestation of `X` that passed at that task's passed head, in Evidence's order, the
head at which the input passed its attestation, told to the worker of each task whose work waits on it, once
(`tellInputHead`, which marks it in Told, as doc.go:593-595 marks a failed head). -/
def roundTells (X : Stepping) : Stepping :=
  X.s.tasks.foldl (fun st t =>
    if (!implements t || !stepsPassed t) = true then st
    else X.s.evidence.foldl (fun st a =>
      if (a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass) = true then
        tellInputHead st t.id t.passedHead "passed" a.readHead
      else st) st) X

/-- doc.go:322-324 and 573-574, the reads of one round on the round's state `s`: for each passed task of `s`, in task
order, the ancestry read its attestation waits for, once in a step (`queueAttestationRead`). -/
def roundReads (s : State) (X : Stepping) : Stepping :=
  s.tasks.foldl (fun st t => if (t.state != TaskPassed) = true then st else queueAttestationRead st s t) X

/-- doc.go:662-663, one round from `X`: its tells, its reads, and each task whose attestation is complete made done
(`roundOf`). -/
def roundWritten (X : Stepping) : Stepping :=
  { roundReads X.s (roundTells X) with s.tasks := roundOf X.s X.s.tasks }

/-- The rounds repeated until a round makes none done, at most `n` of them (as `roundsOf` repeats them). -/
def roundsWritten : Nat → Stepping → Stepping
  | 0, X => X
  | n + 1, X =>
    if doneCount (roundOf X.s X.s.tasks) = doneCount X.s.tasks then roundWritten X
    else roundsWritten n (roundWritten X)

/-- doc.go:47, 300-303, 573-574 and 662-663: what the rounds that make done the tasks whose attestation is complete
write from `X` to `Y`, whole: `Y` is `X` after the rounds (`roundsWritten`), one more than `X` has tasks, each with
its tells and reads numbered one after another from `X`'s last effect id; nothing else. The copy's finish is these
rounds (`SettleAttest.finishAttested_eq`). -/
def RoundsWrite (X Y : Stepping) : Prop := Y = roundsWritten (X.s.tasks.length + 1) X

/-- doc.go:569-574, the merge's gate read on `X` for the task at index `k`: "before it is read, each task whose
attestation is complete is made done, and the ancestry read T's attestation waits for is asked (read_attestations),
once in a step". The rounds, then the ancestry read `k`'s attestation waits for, wherever the gate is read, whatever
the other tasks, but for a task whose work is on main (`onMain`), of which no read is asked: no read of its head can send
merged work back (main's `mergeAttested`, `workflow/attestation.go:867-871` at cybermonklabs/legion#9982's 22fa0ba1).
LEGION ruled on 2026-12-15 (22:33Z) that the code follows doc.go here; the copy's `mergeAttested` asks the read so
(`mergeAttested_reads`). -/
def gateRead (X : Stepping) (k : Nat) : Stepping :=
  let R := roundsWritten (X.s.tasks.length + 1) X
  if onMain (R.s.tasks.getD k default) then R else queueAttestationRead R R.s (R.s.tasks.getD k default)

/-- doc.go:553 and 562-574, the move of a task at index `k` that the merge's gate holds, from `X` to `Y`, whole: the
gate read on `X` (`gateRead`: the rounds make done each task whose attestation is complete and ask the ancestry reads),
then the task waits for attestation (`waitAttestation`, which leaves its running agent); nothing else moves and
nothing else is told. -/
def HeldMove (X : Stepping) (k : Nat) (Y : Stepping) : Prop := Y = waitAttestation (gateRead X k) k

/-- doc.go:557-568, the pass recorded of the task at index `k` of `X` that waits for attestation and moves on: where
the merge's gate is read, the gate read on `X` (`gateRead`); then the task leaves its step's Wait behind. -/
def passedFrom (X : Stepping) (k : Nat) : Stepping :=
  let P := if GateRead (X.s.tasks.getD k default) then gateRead X k else X
  { P with s.tasks := P.s.tasks.set k { P.s.tasks.getD k default with wait := "" } }

/-! ## The stepping at a task's move -/

/-- The body of `settleAttestations`'s loop, in the copy's own words, for the task `t` of the list `settled` that
`finishAttested` left, from the stepping `st`; `settleAttestations_eq` shows the copy runs it. -/
def settleBody (settled : State) (t : Task) (st : Stepping) : Id (ForInStep Stepping) := do
  let (ti, _) := taskIndex st.s.tasks t.id
  let (_, ready) := joinInputs settled.tasks t
  if !implements t && ready &&
      (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
      !joinedCurrent settled.tasks t && t.«at» != 0 then
    return .yield (rejoinAttester st ti)
  let (step, ok) := stepAt t t.«at»
  if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
    return .yield st
  let row := rowAt st.s.rows t.id t.«at» step.role
  if row.completed == 0 && (!githubDecides st.s t (attestedInputs st.s t t.«at») ||
      row.decision.state != DecisionApproved || row.decision.person) then
    return .yield st
  let merged := mergedFailure st.s t row
  let rejected := rowRejects st.s t row && !merged
  let left := step.phase == Reviewing && !githubDecides st.s t (attestedInputs st.s t t.«at») && t.pullState != "" &&
    t.joinedHead != "" && t.pullHead != t.joinedHead
  if !implements t && (!joinedCurrent settled.tasks t ||
      mayRejoinAttester st.s t && (rejected || unreported row || left)) then
    return .yield (rejoinAttester st ti)
  if step.phase == Reviewing && githubDecides st.s t (attestedInputs st.s t t.«at») && !merged &&
      !(row.decision.state == DecisionApproved && row.decision.head == t.pullHead &&
        (!row.decision.person || row.commit != "" || row.record != "")) then
    return .yield st
  let (word, writer) := handoffOf step.phase
  let word := if writer != row.role then "" else word
  let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
  let (ended, worked) := endingOf st.s t step.phase row entry
  let worked := if merged then { worked with result := ResultFailed } else worked
  return .yield (moveOn st ti { word, version := row.version, role := row.role, session := row.session,
                                head := row.commit, verdict := row.verdict, summary := row.summary,
                                body := row.report } ended worked)

/-- The stepping one pass of the loop leaves. -/
def settleStep (settled : State) (t : Task) (st : Stepping) : Stepping :=
  match settleBody settled t st with
  | .yield y => y
  | .done y => y

/-- The stepping the settle's loop holds when it reaches the task at index `j`: what the tasks before it left. -/
def settleAt (st : Stepping) (j : Nat) : Stepping :=
  ((finishAttested st).s.tasks.take j).foldl (fun x t => settleStep (finishAttested st).s t x) (finishAttested st)

/-! ## The rule -/

/-- doc.go line 652: its join is ready, each input it joins passed at a recorded head. -/
def JoinReady (s : State) (t : Task) : Prop := (joinInputs s.tasks t).2 = true

/-- The row of `t`'s step where it stands. -/
def stepRow (s : State) (t : Task) : Row := rowAt s.rows t.id t.«at» (stepAt t t.«at»).1.role

/-- attest.go:851's guard before LEGION's `81211bb4`: a reviewer's step whose row is not completed stands only on the
reviewer's own approval, and any other step stands. `Witnesses/WorkStandsGap.lean` records where it differed from
doc.go:653. -/
def WorkStands (s : State) (t : Task) : Prop :=
  (stepRow s t).role = Reviewer →
    (stepRow s t).completed ≠ 0 ∨ (stepRow s t).decision.state = DecisionApproved ∧ (stepRow s t).decision.person = false

/-- doc.go line 653: a step's work stands once its row completed (Completed above 0, doc.go:16), or on a reviewer's
own approval: the row's Decision, which is the reviewer's of the round (doc.go:99), approved and not a person's. A step
GitHub does not decide (`githubDecides` false: its own work, or every input it attests, on main) stands only on its
completed report: no approval on GitHub passes it, since the report of its agent alone decides it (INFRA-3570 spec v135,
"A review round"). As the Go's settle reads it, whether GitHub decides is read on the settle's stepping `x`, which
holds the inputs as the settle's earlier passes left them. -/
def WorkStandsDoc (s x : State) (t : Task) : Prop :=
  (stepRow s t).completed ≠ 0 ∨
    githubDecides x t (attestedInputs x t t.«at») = true ∧ (stepRow s t).decision.state = DecisionApproved ∧
      (stepRow s t).decision.person = false

/-- INFRA-3570 spec v129 R7: the step's current failure, recorded as defects of work on main, is held by the row's mark
of its run and join (`mergedFailure`), read on the settle's stepping `x`. -/
def MergedRow (s x : State) (t : Task) : Prop := mergedFailure x t (stepRow s t) = true

/-- R7: the settle may rejoin `t` for its step's row: that row, at `t`'s place, holds no mark of its current run's
failure recorded as defects (`mayRejoinAttester`), read on the settle's stepping `x`. A join no longer current reads the
inputs again whatever the row says. -/
def MayRejoin (x : State) (t : Task) : Prop := mayRejoinAttester x t = true

/-- doc.go line 658: that work failed or requested changes, and its failure is no failure of work on main that stood
(`MergedRow`, R7). As the Go's settle reads it on its stepping `x` (`rowRejects`, INFRA-3570 spec v135, "A review round",
LEGION 2026-12-20 18:36Z and 18:41Z): a fail verdict counts only where the report decides (a reviewer's only where GitHub
does not decide the step), and a request for changes on GitHub only where GitHub decides the step, or where it already
failed an input of this attempt before that input reached main (`rowRejects_iff`). -/
def WorkRejected (s x : State) (t : Task) : Prop :=
  rowRejects x t (stepRow s t) = true ∧ ¬ MergedRow s x t

theorem rowRejects_iff (x : State) (t : Task) (row : Row) :
    rowRejects x t row = true ↔
      row.verdict = VerdictFail ∧ (row.role = Reviewer → githubDecides x t (attestedInputs x t t.«at») = false) ∨
        row.decision.state = DecisionChangesRequested ∧
          (githubDecides x t (attestedInputs x t t.«at») = true ∨
            failedInputs x t t.«at» (entryRun x.runs t.id t.«at» (stepAt t t.«at»).1.role).1.entry ≠ []) := by
  unfold rowRejects verdictOf
  by_cases hR : row.role = Reviewer <;> by_cases hG : githubDecides x t (attestedInputs x t t.«at») = true <;>
    simp [hR, hG, VerdictFail, List.length_pos_iff]

/-- A row the settle reads as a rejection failed or requested changes. -/
theorem rowRejects_parts {x : State} {t : Task} {row : Row} (h : rowRejects x t row = true) :
    row.verdict = VerdictFail ∨ row.decision.state = DecisionChangesRequested := by
  rcases (rowRejects_iff x t row).mp h with ⟨h1, -⟩ | ⟨h1, -⟩
  · exact Or.inl h1
  · exact Or.inr h1

/-- doc.go lines 726-728: that step's row holds only the completion a rejoin kept (a completion, no Commit and no
Record) and no reviewer's own approval decides it (`unreported`; LEGION's ruling (A), 2026-12-19 12:50:38Z). -/
def WorkUnreported (s : State) (t : Task) : Prop := unreported (stepRow s t) = true

/-- A review the report decides (`githubDecides` false, read on the settle's stepping `x`) whose task's own pull request
moved past the head the review read (`joinedHead`): no report read the head that pull request would merge, so the
settle joins the task again rather than passing it at a head nobody reviewed (INFRA-3570 spec v135, "A review round";
`passedReviewHead`). -/
def ReviewLeft (x : State) (t : Task) : Prop :=
  (stepAt t t.«at»).1.phase = Reviewing ∧ githubDecides x t (attestedInputs x t t.«at») = false ∧ t.pullState ≠ "" ∧
    t.joinedHead ≠ "" ∧ t.pullHead ≠ t.joinedHead

/-- doc.go lines 733-736: at reviewing only on an approval of its pull request's head, and on a person's approval only
where its reviewer's row holds a report (`RoundRules.Completed`: a Commit or a Record), as the round reads a person's
approval (doc.go:824-825), where GitHub decides the step (`githubDecides`, read on the settle's stepping `x`): a wait
GitHub does not decide (its own work, or every input it attests, is on main; LEGION 2026-12-17 22:52Z and 2026-12-20
18:41Z) is not held for its review, and its gate opens on its own merge. The rejoin keeps of its step's report only the
completion's time and verdict (`rejoinedRow`), so a report from before it passes nothing (LEGION 2026-12-19
11:30:16Z). -/
def ReviewLets (s x : State) (t : Task) : Prop :=
  (stepAt t t.«at»).1.phase = Reviewing → githubDecides x t (attestedInputs x t t.«at») = true → ¬ MergedRow s x t →
    (stepRow s t).decision.state = DecisionApproved ∧ (stepRow s t).decision.head = t.pullHead ∧
      ((stepRow s t).decision.person = true → (stepRow s t).commit ≠ "" ∨ (stepRow s t).record ≠ "")

/-- doc.go lines 654-657: a task that implements nothing, past its first step, its join ready and no longer current,
passed or running with no wait and an unblocked join, whether or not its own work is on main: main's engine rejoins
such a task whose own pull request merged (`workflow/attestation.go:672-677` at 3161ca6b), and the rejoin sends none of
its merged work back (LEGION 2026-12-18 20:16Z, which replaced the skip of 2026-12-17 22:52Z for this rejoin;
(`workflow.startReady`), not a rejoin (LEGION's decision with CHECK, 2026-12-18 15:28Z). A join no longer current reads
the inputs again whatever the step's row says, a recorded failure of work on main too (R7). -/
def RejoinsIdle (s : State) (t : Task) : Prop :=
  implements t = false ∧ JoinReady s t ∧ joinedCurrent s.tasks t = false ∧
    (t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = "" ∧ t.joinBlocked = false) ∧ t.«at» ≠ 0

/-- doc.go lines 652-653 and 657-658: a task running and waiting for attestation at a place of its line whose work
stands, its join ready. -/
def WaitsSettled (s x : State) (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ JoinReady s t ∧ (stepAt t t.«at»).2 = true ∧ WorkStandsDoc s x t

/-- doc.go lines 725-729: such a task that implements nothing, its join no longer current, or its work failed or requested
changes, or its row holding only the completion a rejoin kept (`WorkUnreported`, LEGION's ruling (A) of 2026-12-19
12:50:38Z, whatever a person decided), or its review, which the report decides, left behind by its pull request
(`ReviewLeft`), whether or not its own work is on main: main's engine rejoins such a task whose own pull request merged
(`workflow/attestation.go:719` at 6ad3bb3e), and the rejoin sends none of its merged work back (LEGION 2026-12-19
02:28:59Z, its 2026-12-18 20:16Z rule for this branch, which replaced the skip of 2026-12-17 22:52Z here too;
`MergedNeverBack.lean`). The row's failure, unreported completion or left review drives the rejoin only where the row
holds no recorded failure of work on main (`MayRejoin`, R7); a join no longer current always does. -/
def RejoinsWaiting (s x : State) (t : Task) : Prop :=
  implements t = false ∧ WaitsSettled s x t ∧
    (joinedCurrent s.tasks t = false ∨ MayRejoin x t ∧ (WorkRejected s x t ∨ WorkUnreported s t ∨ ReviewLeft x t))

/-- doc.go lines 737-740: any other such task, at reviewing only on an approval of its pull request's head unless its
own pull request merged to main or its failure stood as defects of work on main. -/
def MovesOn (s x : State) (t : Task) : Prop :=
  WaitsSettled s x t ∧
    ¬ (implements t = false ∧
      (joinedCurrent s.tasks t = false ∨ MayRejoin x t ∧ (WorkRejected s x t ∨ WorkUnreported s t ∨ ReviewLeft x t))) ∧
    ReviewLets s x t

instance (s : State) (t : Task) : Decidable (JoinReady s t) := by unfold JoinReady; infer_instance
instance (s : State) (t : Task) : Decidable (WorkStands s t) := by unfold WorkStands; infer_instance
instance (s x : State) (t : Task) : Decidable (WorkStandsDoc s x t) := by unfold WorkStandsDoc; infer_instance
instance (s x : State) (t : Task) : Decidable (MergedRow s x t) := by unfold MergedRow; infer_instance
instance (x : State) (t : Task) : Decidable (MayRejoin x t) := by unfold MayRejoin; infer_instance
instance (s x : State) (t : Task) : Decidable (WorkRejected s x t) := by unfold WorkRejected; infer_instance
instance (s : State) (t : Task) : Decidable (WorkUnreported s t) := by unfold WorkUnreported; infer_instance
instance (x : State) (t : Task) : Decidable (ReviewLeft x t) := by unfold ReviewLeft; infer_instance
instance (s x : State) (t : Task) : Decidable (ReviewLets s x t) := by unfold ReviewLets; infer_instance
instance (s : State) (t : Task) : Decidable (RejoinsIdle s t) := by unfold RejoinsIdle; infer_instance
instance (s x : State) (t : Task) : Decidable (WaitsSettled s x t) := by unfold WaitsSettled; infer_instance
instance (s x : State) (t : Task) : Decidable (RejoinsWaiting s x t) := by unfold RejoinsWaiting; infer_instance
instance (s x : State) (t : Task) : Decidable (MovesOn s x t) := by unfold MovesOn; infer_instance

/-- doc.go lines 654-656: `t` back at its first attesting place, running, its Pass and JoinAttempt raised, its join
asked. -/
def Rejoined (t : Task) : Task :=
  { t with «at» := firstAttesting t, state := TaskRunning, wait := WaitJoin, pass := t.pass + 1,
           joinAttempt := t.joinAttempt + 1 }

/-- The join asked for `t` at its first attesting place, its attempt raised. -/
def AsksJoin (t : Task) (l : List Effect) : Prop :=
  ∃ f ∈ l, f.kind = EffectJoin ∧ f.join.task = t.id ∧ f.join.attempt = t.joinAttempt + 1 ∧
    f.join.place = firstAttesting t

/-- `t`'s step ended, carrying its row's claim and record: passed, or failed where its row's failure stood as defects of
work on main (`MergedRow`, R7), read on the settle's stepping `x`. -/
def EndsStep (s x : State) (t : Task) (l : List Effect) : Prop :=
  ∃ f ∈ l, f.kind = EffectEndStep ∧ f.step.task = t.id ∧ f.step.place = t.«at» ∧
    f.step.role = (stepAt t t.«at»).1.role ∧ f.step.claim = (stepRow s t).claim ∧
    f.step.record = (stepRow s t).record ∧
    f.step.result = (if mergedFailure x t (stepRow s t) then ResultFailed else ResultPassed)

/-- The run a settle's move ends: `w`, or failed where the row's failure stood as defects of work on main
(`mergedFailure`, R7: the run the gate held ends failed, returning nowhere). -/
def settleWorked (x : State) (t : Task) (row : Row) (w : StepRecord) : StepRecord :=
  if mergedFailure x t row then { w with result := ResultFailed } else w

/-- doc.go line 557's report a move on carries: its row's Version, Role, Session, Commit as Head, Verdict, Summary
and Report as Body, under its phase's handoff word where the row's role writes that phase. -/
def rowHandoff (p : Phase) (row : Row) : Handoff :=
  { word := if (handoffOf p).2 = row.role then (handoffOf p).1 else "", version := row.version,
    role := row.role, session := row.session, head := row.commit, verdict := row.verdict, summary := row.summary,
    body := row.report }

/-! ## The ancestry read the rounds ask -/

/-- doc.go lines 320-322, the ancestry read of `t`'s head: its Task, join Attempt, and the Position and Entry of its
step's latest run. -/
def readOf (s : State) (t : Task) : ReadInputs :=
  { task := t.id, attempt := t.joinAttempt, position := t.«at», entry := (latestRunAt s.runs t.id t.«at»).1.entry }

/-- doc.go lines 320-322 and 569-570: the ancestry read `t`'s attestation waits for is due where its needs are done, no
read of its own current head stands for the inputs it needs now (`readStands`: a merged pull request is none,
cybermonklabs/legion#9982; a head is read once for the inputs it compared, and again once they change, main's
`ReadStands` at 22fa0ba1), and its step has run. -/
def ReadDue (s : State) (t : Task) : Prop :=
  inputsDone s.tasks t = true ∧ readStands s t = false ∧ (latestRunAt s.runs t.id t.«at»).2 = true

instance (s : State) (t : Task) : Decidable (ReadDue s t) := by unfold ReadDue; infer_instance

/-- The effects `effs` ask `t`'s ancestry read. -/
def AsksRead (s : State) (t : Task) (effs : List Effect) : Prop :=
  ∃ f ∈ effs, f.kind = EffectReadInputs ∧ f.inputs = readOf s t

/-! ## Where a task made done came from -/

/-- doc.go lines 651-652, 551 and 562-569: where a task the settle's input `st` did not have done is made done. Its
attestation was complete by the rounds' reading of the input; or it moved on by its own move, read on the stepping the
settle holds at it (`settleAt`); or another task `n` moved on where the merge's gate is read, and the gate's rounds on
the stepping at `n`'s move make it done. -/
def DoneOrigin (st : Stepping) (k : Nat) : Prop :=
  ((finishedTasks st.s).getD k default).state = TaskDone ∨
  MovesOn st.s (settleAt st k).s (st.s.tasks.getD k default) ∨
  ∃ n, n < st.s.tasks.length ∧ n ≠ k ∧ MovesOn st.s (settleAt st n).s (st.s.tasks.getD n default) ∧
    GateRead (st.s.tasks.getD n default) ∧ ((finishedTasks (settleAt st n).s).getD k default).state = TaskDone

/-- Each task done in `x` and not in the input has a `DoneOrigin`. -/
def DoneInv (st x : Stepping) : Prop :=
  ∀ k, (x.s.tasks.getD k default).state = TaskDone → (st.s.tasks.getD k default).state ≠ TaskDone → DoneOrigin st k

/-! ## The copy's gate reads `GateOpensAt` -/

theorem growAttested_lastEffect (s : State) (L : Core.EffectID) (task : String) :
    ∀ (fuel : Nat) (r : List String), growAttested { s with lastEffect := L } task fuel r = growAttested s task fuel r
  | 0, _ => rfl
  | fuel + 1, r => by
    rw [growAttested, growAttested, show attestedPass { s with lastEffect := L } task r = attestedPass s task r from rfl]
    cases attestedPass s task r with
    | none => rfl
    | some p =>
      obtain ⟨r', g⟩ := p
      dsimp only
      rw [growAttested_lastEffect s L task fuel r']

theorem complete_lastEffect (s : State) (L : Core.EffectID) (t : Task) :
    AttestationComplete { s with lastEffect := L } t ↔ AttestationComplete s t := by
  unfold AttestationComplete
  have h1 : taskAttested { s with lastEffect := L } t.id = taskAttested s t.id := growAttested_lastEffect s L _ _ _
  rw [h1]
  exact Iff.rfl

theorem queue_state (st : Stepping) (s : State) (T : Task) :
    (queueAttestationRead st s T).s = st.s ∨
      (queueAttestationRead st s T).s = { st.s with lastEffect := st.s.lastEffect + 1 } := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals first | exact Or.inl rfl | exact Or.inr rfl

theorem others_loop (tid : String) (F : Stepping) : ∀ L : List Task,
    (forIn L ((none : Option (Bool × Stepping)), ()) fun u (_ : Option (Bool × Stepping) × Unit) =>
      if (u.id != tid && !inputDone u) = true then pure (ForInStep.done (some (false, F), ()))
      else pure (ForInStep.yield (none, ())) : Id (Option (Bool × Stepping) × Unit)).run.fst =
    if L.any (fun u => u.id != tid && !inputDone u) then some (false, F) else none
  | [] => rfl
  | u :: L => by
    rw [List.forIn_cons]
    by_cases h : (u.id != tid && !inputDone u) = true
    · simp only [h, ↓reduceIte, List.any_cons, Bool.true_or]
      rfl
    · have h' : (u.id != tid && !inputDone u) = false := by simpa using h
      simp only [h', Bool.false_eq_true, ↓reduceIte, List.any_cons, Bool.false_or]
      exact others_loop tid F L

/-- The gate's ancestry read on the rounds' stepping `F` for its task `t`: none where `t`'s work is on main (`onMain`),
else `queueAttestationRead`. It changes no task, and at most the last effect id of the state. -/
theorem gateQueue_state (F : Stepping) (t : Task) :
    (if onMain t then F else queueAttestationRead F F.s t).s = F.s ∨
      (if onMain t then F else queueAttestationRead F F.s t).s = { F.s with lastEffect := F.s.lastEffect + 1 } := by
  by_cases hm : onMain t = true
  · rw [if_pos hm]
    exact Or.inl rfl
  · rw [if_neg hm]
    exact queue_state F F.s t

/-- doc.go:569-574, where the merge's gate is read: "before it is read, each task whose attestation is complete is made
done, and the ancestry read T's attestation waits for is asked (read_attestations), once in a step". The gate's
stepping is the rounds (`finishAttested`), then `T`'s ancestry read (`queueAttestationRead`), whatever the other
tasks: a gate that another task keeps shut asks the read too. LEGION ruled on 2026-12-15 (22:33Z) that the code
follows doc.go here. A task whose work is on main (`onMain`) is asked no read at its gate: the gate's stepping is the
rounds alone (main's `mergeAttested`, `workflow/attestation.go:867-871` at cybermonklabs/legion#9982's 22fa0ba1). -/
theorem mergeAttested_reads (st : Stepping) (ti : Nat) :
    (mergeAttested st ti).2 =
      (let F := finishAttested st; let t := F.s.tasks.getD ti default;
        if onMain t then F else queueAttestationRead F F.s t) := by
  unfold mergeAttested
  simp only [Id.run_bind]
  rw [others_loop]
  generalize finishAttested st = F
  generalize F.s.tasks.getD ti default = t
  generalize hG : (if onMain t = true then F else queueAttestationRead F F.s t) = G
  by_cases ha : G.s.tasks.any (fun u => u.id != t.id && !inputDone u) = true
  · simp only [ha, ↓reduceIte, Id.run_pure]
  · have ha' : G.s.tasks.any (fun u => u.id != t.id && !inputDone u) = false := by
      simpa using ha
    simp only [ha', Bool.false_eq_true, ↓reduceIte, Id.run_pure]

/-- The copy's gate reads `GateOpen`: `mergeAttested` lets the pass through exactly where the gate opens. -/
theorem gate_iff (st : Stepping) (ti : Nat) : (mergeAttested st ti).1 = true ↔ GateOpensAt st ti := by
  unfold mergeAttested GateOpensAt GateOpen
  simp only [Id.run_bind]
  rw [others_loop]
  generalize finishAttested st = F
  generalize F.s.tasks.getD ti default = t
  have hGs := gateQueue_state F t
  generalize (if onMain t = true then F else queueAttestationRead F F.s t) = G at hGs ⊢
  have hQt : G.s.tasks = F.s.tasks := by
    rcases hGs with h | h <;> rw [h]
  by_cases ha : G.s.tasks.any (fun u => u.id != t.id && !inputDone u) = true
  · simp only [ha, ↓reduceIte, Id.run_pure]
    obtain ⟨u, hu, hc⟩ := List.any_eq_true.mp ha
    rw [hQt] at hu
    simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true'] at hc
    constructor
    · intro h; simp at h
    · rintro ⟨hall, -⟩
      rw [hall u hu hc.1] at hc
      exact absurd hc.2 (by decide)
  · have ha' : G.s.tasks.any (fun u => u.id != t.id && !inputDone u) = false := by
      simpa using ha
    simp only [ha', Bool.false_eq_true, ↓reduceIte, Id.run_pure]
    have hall : ∀ u ∈ F.s.tasks, u.id ≠ t.id → inputDone u = true := by
      intro u hu hne
      have := List.any_eq_false.mp ha' u (by rw [hQt]; exact hu)
      simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true', not_and, Bool.not_eq_false] at this
      exact this hne
    have hconj : ∀ q : State, ((onMain t || (passedHeadCurrent q t && inputsDone q.tasks t &&
        joinedCurrent q.tasks t && taskAttested q t.id && attesterCovered q t t.id && containsAttestationHeads q t)) = true ↔
        (onMain t = true ∨ AttestationComplete q t)) := by
      intro q
      unfold AttestationComplete
      simp only [Bool.or_eq_true, Bool.and_eq_true]
      constructor
      · rintro (h | ⟨⟨⟨⟨⟨h1, h2⟩, h3⟩, h4⟩, h5⟩, h6⟩)
        · exact Or.inl h
        · exact Or.inr ⟨h2, h3, h4, h5, h6, h1⟩
      · rintro (h | ⟨h2, h3, h4, h5, h6, h1⟩)
        · exact Or.inl h
        · exact Or.inr ⟨⟨⟨⟨⟨h1, h2⟩, h3⟩, h4⟩, h5⟩, h6⟩
    rw [hconj]
    have hQ : (onMain t = true ∨ AttestationComplete G.s t) ↔
        (onMain t = true ∨ AttestationComplete F.s t) := by
      rcases hGs with h | h
      · rw [h]
      · rw [h, complete_lastEffect]
    rw [hQ]
    exact ⟨fun h => ⟨hall, h⟩, fun h => h.2⟩

/-- info: 'Workflow.SettleAttest.growAttested_lastEffect' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms growAttested_lastEffect
/-- info: 'Workflow.SettleAttest.complete_lastEffect' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms complete_lastEffect
/-- info: 'Workflow.SettleAttest.queue_state' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms queue_state
/-- info: 'Workflow.SettleAttest.others_loop' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms others_loop
/-- info: 'Workflow.SettleAttest.gate_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_iff
/--
info: 'Workflow.SettleAttest.mergeAttested_reads' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms mergeAttested_reads

end SettleAttest

end Workflow
