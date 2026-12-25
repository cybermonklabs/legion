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

<<<<<<< HEAD
/-- A task's attestation is complete when its needs are done, its join is current, and its
attesters and each attester of the inputs they co-read covered their inputs. If the task
implements or merges, its join also holds every required head from a step of the current plan
whose task does not read it. The read of its own head must stand for the inputs it needs now. -/
||||||| parent of 1bf5146b19f66 (proof(daemon): compose gate progress with sg5)
/-- doc.go lines 623-634: a task's attestation is complete where its needs are done, its join is current, every
attester of it and of each input they co-read covered its inputs, where it implements or merges its join holds the head
at which each input was attested by an attester that does not read it (`containsAttestationHeads`, LEGION's ruling of
2026-12-18 08:34Z), and its own head is current: a read of it stands for the inputs it needs now (`readStands`, main's
`ReadStands` at cybermonklabs/legion#9982's 22fa0ba1). -/
=======
/-- A task's attestation is complete where its needs are done, its join is current, every attester of it and of each
input they co-read covered its inputs, and a read of its own head stands for the inputs it needs now (`readStands`).
Where the task implements or merges, its join must also hold each head read by a current-plan attester of an input
that does not read the task (`containsAttestationHeads`). -/
>>>>>>> 1bf5146b19f66 (proof(daemon): compose gate progress with sg5)
def AttestationComplete (s : State) (t : Task) : Prop :=
  inputsDone s.tasks t = true ∧ joinedCurrent s.tasks t = true ∧ taskAttested s t.id = true ∧
    attesterCovered s t = true ∧ containsAttestationHeads s t = true ∧ passedHeadCurrent s t = true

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
current, every attester of `t` and of each input they co-read covered its inputs, and, where `t` implements or
merges, its join holds the heads required by the current plan's attesters that do not read `t` (`AttestationComplete`). -/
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
passed, in task order, and each attestation named by the plan that passed at that task's passed head, in evidence
order, tell the head it read to the worker of each task whose work waits on it, once (`tellInputHead`). -/
def roundTells (X : Stepping) : Stepping :=
  X.s.tasks.foldl (fun st t =>
    if (!implements t || !stepsPassed t) = true then st
    else X.s.evidence.foldl (fun st a =>
      if (a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass &&
          attestationNamed X.s.tasks a) = true then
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

/-- The body of `settlePass` for a task from the snapshot that `finishAttested` left.
The verifier guard reads the current stepping `st`, after the preceding tasks, not that snapshot.
`settlePass_eq` shows the copy runs this body. -/
def settleBody (settled : State) (t : Task) (st : Stepping) : Id (ForInStep Stepping) := do
  let (ti, _) := taskIndex st.s.tasks t.id
  let (_, ready) := joinInputs settled.tasks t
  if !implements t && ready &&
      (t.state == TaskPassed || t.state == TaskRunning && t.wait == "" && !t.joinBlocked) &&
      !joinedCurrent settled.tasks t && t.«at» != 0 then
    return .yield (rejoinAttester st ti false)
  let (step, ok) := stepAt t t.«at»
  if t.state != TaskRunning || t.wait != WaitAttestation || !ready || !ok then
    return .yield st
  let row := rowAt st.s.rows t.id t.«at» step.role
  if row.completed == 0 && (row.decision.state != DecisionApproved || row.decision.person) then
    if !implements t && t.joinedHead == "" && !(latestRunAt settled.runs t.id (firstAttesting t)).2 then
      return .yield (rejoinAttester st ti true)
    return .yield st
  let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
  if !implements t && (rejected || unreported row || !joinedCurrent settled.tasks t) then
    if aTaskVerifies st.s.tasks then
      return .yield (rejoinAttester st ti false)
    if !rejected && !unreported row && gateSnapshotSame settled t then
      if !readStands settled t then
        if inputsDone settled.tasks t then
          let (next, queued) := queueAttestationReadAtRun st settled t
          if queued then
            return .yield next
        if t.joinBlocked then
          return .yield (tellGateStalled st t)
      else if t.joinBlocked && !passMoved settled t then
        return .yield (tellGateWorkStalled st t)
    return .yield (rejoinAttester st ti false)
  if step.phase == Reviewing && !onMain t &&
      !(row.decision.state == DecisionApproved && carriedTo t row.decision.head &&
        (!row.decision.person || row.commit != "" || row.record != "")) then
    return .yield st
  let (word, writer) := handoffOf step.phase
  let word := if writer != row.role then "" else word
  let (entry, _) := entryRun st.s.runs t.id t.«at» step.role
  let (ended, worked) := endingOf st.s t step.phase row entry
  return .yield (moveOn st ti { word, version := row.version, role := row.role, session := row.session,
                                head := row.commit, verdict := row.verdict, summary := row.summary,
                                body := row.report, record := row.record } ended worked)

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

/-- attest.go:851's guard before LEGION's `81211bb4`: a reviewer's step whose row is not completed stands only on the
reviewer's own approval, and any other step stands. `Witnesses/WorkStandsGap.lean` records where it differed from
doc.go:653. -/
def WorkStands (s : State) (t : Task) : Prop :=
  (stepRow s t).role = Reviewer →
    (stepRow s t).completed ≠ 0 ∨ (stepRow s t).decision.state = DecisionApproved ∧ (stepRow s t).decision.person = false

/-- doc.go line 653: a step's work stands once its row completed (Completed above 0, doc.go:16), or on a reviewer's
own approval: the row's Decision, which is the reviewer's of the round (doc.go:99), approved and not a person's. -/
def WorkStandsDoc (s : State) (t : Task) : Prop :=
  (stepRow s t).completed ≠ 0 ∨
    (stepRow s t).decision.state = DecisionApproved ∧ (stepRow s t).decision.person = false

/-- doc.go line 658: that work failed or requested changes. -/
def WorkRejected (s : State) (t : Task) : Prop :=
  (stepRow s t).verdict = VerdictFail ∨ (stepRow s t).decision.state = DecisionChangesRequested

/-- doc.go lines 726-728: that step's row holds only the completion a rejoin kept (a completion, no Commit and no
Record) and no reviewer's own approval decides it (`unreported`; LEGION's ruling (A), 2026-12-19 12:50:38Z). -/
def WorkUnreported (s : State) (t : Task) : Prop := unreported (stepRow s t) = true

/-- doc.go lines 733-736: at reviewing only on an approval of its pull request's head, or of a head from which only
merges of main lead to it (`carriedTo`: each pass carries across a merge of main), and on a person's approval only
where its reviewer's row holds a report (`RoundRules.Completed`: a Commit or a Record), as the round reads a person's
approval (doc.go:824-825), unless the task's own pull request merged to main: such a task stands as on main and its
gate opens on its own merge. The rejoin keeps of its step's report only the completion's time and verdict
(`rejoinedRow`), so a report from before it passes nothing. -/
def ReviewLets (s : State) (t : Task) : Prop :=
  (stepAt t t.«at»).1.phase = Reviewing → onMain t = false →
    (stepRow s t).decision.state = DecisionApproved ∧ carriedTo t (stepRow s t).decision.head = true ∧
      ((stepRow s t).decision.person = true → (stepRow s t).commit ≠ "" ∨ (stepRow s t).record ≠ "")

/-- doc.go lines 654-657: a task that implements nothing, past its first step, its join ready and no longer current,
passed or running with no wait and an unblocked join, whether or not its own work is on main: main's engine rejoins
such a task whose own pull request merged (`workflow/attestation.go:672-677` at 3161ca6b), and the rejoin sends none of
its merged work back (LEGION 2026-12-18 20:16Z, which replaced the skip of 2026-12-17 22:52Z for this rejoin;
`MergedNeverBack.lean`). A task before its first step waits for its needs: its first start is the engine's
(`workflow.startReady`), not a rejoin (LEGION's decision with CHECK, 2026-12-18 15:28Z). -/
def RejoinsIdle (s : State) (t : Task) : Prop :=
  implements t = false ∧ JoinReady s t ∧ joinedCurrent s.tasks t = false ∧
    (t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = "" ∧ t.joinBlocked = false) ∧ t.«at» ≠ 0

/-- doc.go lines 652-653 and 657-658: a task running and waiting for attestation at a place of its line whose work
stands, its join ready. -/
def WaitsSettled (s : State) (t : Task) : Prop :=
  t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ JoinReady s t ∧ (stepAt t t.«at»).2 = true ∧ WorkStandsDoc s t

/-- doc.go lines 725-729: such a task that implements nothing, its work failed or requested changes, or its row holding
only the completion a rejoin kept (`WorkUnreported`, LEGION's ruling (A) of 2026-12-19 12:50:38Z, whatever a person
decided), or its join no longer current where the snapshot its last join carried is not the one its gate reads now
(`gateSnapshotSame`), or is while its read cannot be queued (a read of its head stands, a need is not done on the tasks
the rounds leave, `finishedTasks`, or no run stands at its place) and its join is not blocked or its pass moved
(`passMoved`: it waits at its merge's gate, a read of its head stands, and a commit that is no merge of main moved its
own pull request off that head; doc.go: "A moved pass rejoins instead of telling a work stall") (`settlePass` in
Step.lean: a join can still merge what is missing), whether or not its own work is on main: main's engine rejoins
such a task whose own pull request merged (`workflow/attestation.go:719` at 6ad3bb3e), and the rejoin sends none of
its merged work back (LEGION 2026-12-19 02:28:59Z, its 2026-12-18 20:16Z rule for this branch, which replaced the
skip of 2026-12-17 22:52Z here too; `MergedNeverBack.lean`). A moved pass has a standing read (`passMoved` reads
`readStands`), so where no read stands the join unblocked alone rejoins, as the copy's unread branch reads it. Before
the snapshot guard the third case was the join no longer current alone; with the snapshot the same, a queueable read
is queued (`QueuesRead`), and with the join blocked the architect is told (`TellsUnreadStalled`, and
`TellsWorkStalled` where the pass did not move). A rejected or unreported row still selects the rejoin regardless of
the snapshot. An active verifier at the task's turn takes precedence over all three alternatives
(`SettleAttest.GateOutcome`). -/
def RejoinsWaiting (s : State) (t : Task) : Prop :=
  implements t = false ∧ WaitsSettled s t ∧
    (WorkRejected s t ∨ WorkUnreported s t ∨
      joinedCurrent s.tasks t = false ∧
        (gateSnapshotSame s t = false ∨
          (t.joinBlocked = false ∨ passMoved s t = true) ∧
            (readStands s t = true ∨ inputsDone (finishedTasks s) t = false ∨
              (latestRunAt s.runs t.id t.«at»).2 = false)))

/-- The settle's queued read (Go's and the copy's `settleAttestations`, `Step.lean:544-549`): such a task
that implements nothing, its work neither failed nor requested changes nor unreported, its join no longer current, the
snapshot its last join carried the one its gate reads now (`gateSnapshotSame`), no read of its own head standing
(`readStands`), its needs done on the tasks the rounds leave (`finishedTasks`, which the copy's guard reads), and a run
of it standing at its place, whose entry the read names. A rejoin would ask that same join again, so the settle asks
the ancestry read of the task's head instead (`queueAttestationRead`, on the state the rounds leave): no task moves,
and the effects grow by that read at most (none where it is asked already). -/
def QueuesRead (s : State) (t : Task) : Prop :=
  implements t = false ∧ WaitsSettled s t ∧ ¬ WorkRejected s t ∧ ¬ WorkUnreported s t ∧
    joinedCurrent s.tasks t = false ∧ gateSnapshotSame s t = true ∧ readStands s t = false ∧
    inputsDone (finishedTasks s) t = true ∧ (latestRunAt s.runs t.id t.«at»).2 = true

/-- The settle's notice of a read it cannot queue for a blocked join (`Step.lean:550-552`): such a task that
implements nothing, its work neither failed nor requested changes nor unreported, its join no longer current, the
snapshot its last join carried the one its gate reads now, no read of its own head standing, a need not done on the
tasks the rounds leave or no run of it at its place (so no read can be asked), and its last join blocked. A rejoin
would ask that same blocked join again, so the settle tells the architect once, per issue, generation, task and join
attempt (`stallTold`), that the task has no current read or lacks attestation heads (`tellGateStalled`): no task moves,
and the effects grow by that notice at most. -/
def TellsUnreadStalled (s : State) (t : Task) : Prop :=
  implements t = false ∧ WaitsSettled s t ∧ ¬ WorkRejected s t ∧ ¬ WorkUnreported s t ∧
    joinedCurrent s.tasks t = false ∧ gateSnapshotSame s t = true ∧ readStands s t = false ∧
    (inputsDone (finishedTasks s) t = false ∨ (latestRunAt s.runs t.id t.«at»).2 = false) ∧ t.joinBlocked = true

/-- The settle's notice of work a blocked join lacks (`Step.lean:553-555`): such a task that implements
nothing, its work neither failed nor requested changes nor unreported, its join no longer current, the snapshot its last
join carried the one its gate reads now, a read of its own head standing, its last join blocked (it conflicted or
could not merge), and its pass not moved (`passMoved` false: it does not wait at its merge's gate, or no commit that is
no merge of main moved its own pull request off that head; a moved pass rejoins instead, `RejoinsWaiting`). A rejoin
would ask that same blocked join again, so the settle tells the architect once, per issue, generation, task and join
attempt (`stallTold`), which inputs the head does not contain (`tellGateWorkStalled`): no task moves, and the effects
grow by that notice at most. -/
def TellsWorkStalled (s : State) (t : Task) : Prop :=
  implements t = false ∧ WaitsSettled s t ∧ ¬ WorkRejected s t ∧ ¬ WorkUnreported s t ∧
    joinedCurrent s.tasks t = false ∧ gateSnapshotSame s t = true ∧ readStands s t = true ∧ t.joinBlocked = true ∧
    passMoved s t = false

/-- The told record of a stall at the merge's gate of `t` in `s` (`tellGateStalled`, `tellGateWorkStalled`): one per
issue, generation, task and join attempt. -/
def stallTold (s : State) (t : Task) : Told :=
  { kind := ToldGateStalled, key := s!"{s.issue}:{s.generation}:{t.id}:{t.joinAttempt}" }

/-- doc.go lines 737-740: any other such task, at reviewing only on an approval of its pull request's head unless its
own pull request merged to main. A task that implements nothing and whose join is no longer current moves on in
no case: it rejoins (`RejoinsWaiting`), has its read queued (`QueuesRead`), or has its stall told
(`TellsUnreadStalled`, `TellsWorkStalled`). -/
def MovesOn (s : State) (t : Task) : Prop :=
  WaitsSettled s t ∧
    ¬ (implements t = false ∧ (WorkRejected s t ∨ WorkUnreported s t ∨ joinedCurrent s.tasks t = false)) ∧
    ReviewLets s t

/-- LEGION's ruling of 2026-12-19 11:30:16Z (option (a), INFRA-6532; ClassifyJoinWait's case (iii), ProgressProof's
`fj_moves`): a task that implements nothing, running and waiting for attestation at a place of its line, its join
ready, whose work does not stand, before its first join: no joined head, and no run of its own at its first attesting
place. A request for changes at that join sent an input back (`returnAttested`) before its step ever ran, so it has no
report a later settle could stand on, and its step's start was the one held behind the join. Once its inputs pass
again it is rejoined, its join carried. -/
def RejoinsUnjoined (s : State) (t : Task) : Prop :=
  implements t = false ∧ t.joinedHead = "" ∧ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ JoinReady s t ∧
    (stepAt t t.«at»).2 = true ∧ ¬ WorkStandsDoc s t ∧ (latestRunAt s.runs t.id (firstAttesting t)).2 = false

instance (s : State) (t : Task) : Decidable (JoinReady s t) := by unfold JoinReady; infer_instance
instance (s : State) (t : Task) : Decidable (WorkStands s t) := by unfold WorkStands; infer_instance
instance (s : State) (t : Task) : Decidable (WorkStandsDoc s t) := by unfold WorkStandsDoc; infer_instance
instance (s : State) (t : Task) : Decidable (WorkRejected s t) := by unfold WorkRejected; infer_instance
instance (s : State) (t : Task) : Decidable (WorkUnreported s t) := by unfold WorkUnreported; infer_instance
instance (s : State) (t : Task) : Decidable (ReviewLets s t) := by unfold ReviewLets; infer_instance
instance (s : State) (t : Task) : Decidable (RejoinsIdle s t) := by unfold RejoinsIdle; infer_instance
instance (s : State) (t : Task) : Decidable (WaitsSettled s t) := by unfold WaitsSettled; infer_instance
instance (s : State) (t : Task) : Decidable (RejoinsWaiting s t) := by unfold RejoinsWaiting; infer_instance
instance (s : State) (t : Task) : Decidable (QueuesRead s t) := by unfold QueuesRead; infer_instance
instance (s : State) (t : Task) : Decidable (TellsUnreadStalled s t) := by
  unfold TellsUnreadStalled; infer_instance
instance (s : State) (t : Task) : Decidable (TellsWorkStalled s t) := by unfold TellsWorkStalled; infer_instance
instance (s : State) (t : Task) : Decidable (MovesOn s t) := by unfold MovesOn; infer_instance
instance (s : State) (t : Task) : Decidable (RejoinsUnjoined s t) := by unfold RejoinsUnjoined; infer_instance

/-- The settle's rejoin cases, the three a task that implements nothing goes back to its first attesting place in:
idle with a stale join (`RejoinsIdle`), waiting at a step whose work stands and sends it back (`RejoinsWaiting`), and
waiting before its first join at a step whose work does not stand (`RejoinsUnjoined`). -/
def Rejoins (s : State) (t : Task) : Prop := RejoinsIdle s t ∨ RejoinsWaiting s t ∨ RejoinsUnjoined s t

instance (s : State) (t : Task) : Decidable (Rejoins s t) := by unfold Rejoins; infer_instance

theorem Rejoins.idle {s : State} {t : Task} (h : RejoinsIdle s t) : Rejoins s t := Or.inl h
theorem Rejoins.waiting {s : State} {t : Task} (h : RejoinsWaiting s t) : Rejoins s t := Or.inr (Or.inl h)
theorem Rejoins.unjoined {s : State} {t : Task} (h : RejoinsUnjoined s t) : Rejoins s t := Or.inr (Or.inr h)

/-- doc.go lines 654-656: `t` back at its first attesting place, running, its Pass and JoinAttempt raised, its join
asked. -/
def Rejoined (t : Task) : Task :=
  { t with «at» := firstAttesting t, state := TaskRunning, wait := WaitJoin, pass := t.pass + 1,
           joinAttempt := t.joinAttempt + 1 }

/-- The join asked for `t` at its first attesting place, its attempt raised. -/
def AsksJoin (t : Task) (l : List Effect) : Prop :=
  ∃ f ∈ l, f.kind = EffectJoin ∧ f.join.task = t.id ∧ f.join.attempt = t.joinAttempt + 1 ∧
    f.join.place = firstAttesting t

/-- `t`'s step ended, passed, carrying its row's claim and record. -/
def EndsStep (s : State) (t : Task) (l : List Effect) : Prop :=
  ∃ f ∈ l, f.kind = EffectEndStep ∧ f.step.task = t.id ∧ f.step.place = t.«at» ∧
    f.step.role = (stepAt t t.«at»).1.role ∧ f.step.claim = (stepRow s t).claim ∧
    f.step.record = (stepRow s t).record ∧ f.step.result = ResultPassed

/-- doc.go line 557's report a move on carries: its row's Version, Role, Session, Commit as Head, Verdict, Summary,
Report as Body and Record, under its phase's handoff word where the row's role writes that phase. -/
def rowHandoff (p : Phase) (row : Row) : Handoff :=
  { word := if (handoffOf p).2 = row.role then (handoffOf p).1 else "", version := row.version,
    role := row.role, session := row.session, head := row.commit, verdict := row.verdict, summary := row.summary,
    body := row.report, record := row.record }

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
attestation was complete by the rounds' reading of the input; or it moved on by its own move; or another task `n`
moved on where the merge's gate is read, and the gate's rounds on the stepping at `n`'s move make it done. -/
def DoneOrigin (st : Stepping) (k : Nat) : Prop :=
  ((finishedTasks st.s).getD k default).state = TaskDone ∨
  MovesOn st.s (st.s.tasks.getD k default) ∨
  ∃ n, n < st.s.tasks.length ∧ n ≠ k ∧ MovesOn st.s (st.s.tasks.getD n default) ∧
    GateRead (st.s.tasks.getD n default) ∧ ((finishedTasks (settleAt st n).s).getD k default).state = TaskDone

/-- Each task done in `x` and not in the input has a `DoneOrigin`. -/
def DoneInv (st x : Stepping) : Prop :=
  ∀ k, (x.s.tasks.getD k default).state = TaskDone → (st.s.tasks.getD k default).state ≠ TaskDone → DoneOrigin st k

/-! ## The copy's gate reads `GateOpensAt` -/

theorem growAttested_lastEffect (s : State) (L : Core.EffectID) :
    ∀ (fuel : Nat) (r : List String), growAttested { s with lastEffect := L } fuel r = growAttested s fuel r
  | 0, _ => rfl
  | fuel + 1, r => by
    rw [growAttested, growAttested, show attestedPass { s with lastEffect := L } r = attestedPass s r from rfl]
    cases attestedPass s r with
    | none => rfl
    | some p =>
      obtain ⟨r', g⟩ := p
      dsimp only
      rw [growAttested_lastEffect s L fuel r']

theorem complete_lastEffect (s : State) (L : Core.EffectID) (t : Task) :
    AttestationComplete { s with lastEffect := L } t ↔ AttestationComplete s t := by
  unfold AttestationComplete
  have h1 : taskAttested { s with lastEffect := L } t.id = taskAttested s t.id := growAttested_lastEffect s L _ _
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
        joinedCurrent q.tasks t && taskAttested q t.id && attesterCovered q t && containsAttestationHeads q t)) = true ↔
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
