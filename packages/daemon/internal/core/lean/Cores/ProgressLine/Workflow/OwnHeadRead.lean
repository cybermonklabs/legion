import Cores.ProgressLine.Workflow.SettleAttest
import Cores.ProgressLine.Workflow.Witnesses.OwnHeadRead

namespace ProgressLine
open _root_.Workflow

/-!
# A task is finished only on the read of its own current head (cybermonklabs/legion#9982)

#9982 (LEGION, INFRA-3570; open at `b868a608`) fixes main's engine: a task with attestations is done only at a head
whose own ancestry read found every input. Before it, a task's pass carried its join's inputs to its new head unread, a
read that found an input missing kept it (the read's answer was merged into the carried inputs), and a pull request
merged at that head let the task finish with no read at all.

The copy's record of what a task's head holds is `joinedHead` and `joinedInputs`. `joinedInputs` names the head an
ancestry read of the task's own head read under the task's own key (`ownKey`, Go's `"head:" + t.ID`,
`daemon/outbox_task_attestations.go:103`). The engine writes that read's answer (`attestationJoined`), which the copy
does not model; with #9982 it writes the answer alone, so where the key names `joinedHead`, `joinedInputs` is what the
read of `joinedHead` found. A pass moves `joinedHead` to the pass's head and keeps `joinedInputs` (`passAttested`), so
the key then names the older head; the copy's writer of a report's read, `keepAttestations`, writes no such key.

`ReadFound s T` is the rule: a read of `T`'s own current head stands, and it found every input `T`'s attesters need.
`finishAttested_reads_own_head` states it over every stepping, for `finishAttested`, the settle's finish and the only
maker of done tasks that do not merge in any step (`done_only_through_attestation`, DoneOnlyStep.lean):
every task it makes done reads `ReadFound` in its output. `gate_opens_on_own_head_read` states it for the merge's gate,
which attests the task that merges, but for a task whose own pull request merged to main, which stands as merged at its
gate (LEGION's decision of 2026-12-17 04:13Z, the spec's R7 and R24 at v104 and v105). `Faults/MergedHeadProves.lean`
plants the copy before the fix, which takes a merged pull request for the read, and `Witnesses/OwnHeadRead.lean` holds
#9982's table on the copy's step.
-/

namespace Workflow

namespace OwnHeadRead

open SettleAttest

set_option linter.unusedSimpArgs false

/-- The key under which the ancestry read of `t`'s own head records the head it read (Go's `"head:" + t.ID`). -/
def ownKey (t : Task) : String := "head:" ++ t.id

/-- The key under which a task's record holds the head at which attestation `a` read its input. -/
def attestationKey (a : Attestation) : String := s!"attestation:{a.task}:{a.attester}:{a.position}"

/-- #9982's rule, of task `T` in state `s`: a read of `T`'s own current head stands — `T` has a joined head, the head
of its last own pass, and its record names that head under `T`'s own key, which only the ancestry read of that head
writes — and that read found every input `T`'s attesters need. Each input `T`'s join takes now (each need and
implementation input at the head it passed at, and a need's work head, `joinInputs`) is `T`'s own head or is held under
its key; and, where `T` implements or merges, for each passed attestation of an implementation input of `T` by an
attester that does not read `T`, at the input's passed head, the head it read is `T`'s own or is held under its key. A
task that neither implements nor merges has no head of its own to hold (R7; LEGION's decision of 2026-12-18 08:34Z,
#10082: the attestation-head fence applies only to a task that implements or merges, `containsAttestationHeads`). -/
def ReadFound (s : State) (T : Task) : Prop :=
  T.joinedHead ≠ "" ∧ headOf T.joinedInputs (ownKey T) = T.joinedHead ∧
    (joinInputs s.tasks T).2 = true ∧
    (∀ i ∈ (joinInputs s.tasks T).1, T.joinedHead = i.head ∨ headOf T.joinedInputs i.key = i.head) ∧
    ((implements T || merges T) = true → ∀ a ∈ s.evidence, a.task ∈ implementationInputs s.tasks T →
      a.verdict = VerdictPass → reads s.tasks a.attester T.id = false → (taskOf s.tasks a.task).2 = true →
      (taskOf s.tasks a.task).1.passedHead = a.sourceHead →
      T.joinedHead = a.readHead ∨ headOf T.joinedInputs (attestationKey a) = a.readHead)

/-- The statement over a finish `finish` (the copy's `finishAttested`, or a planted one): from every stepping, every
task the finish holds done that its input did not hold done reads `ReadFound` in the finish's output. -/
def FinishesOnOwnHeadRead (finish : Stepping → Stepping) : Prop :=
  ∀ (st : Stepping) (j : Nat), ((finish st).s.tasks.getD j default).state = TaskDone →
    (st.s.tasks.getD j default).state ≠ TaskDone → ReadFound (finish st).s ((finish st).s.tasks.getD j default)

/-! ## What the gate's parts say -/

theorem ownHeadCovered_spec {t : Task} (h : ownHeadCovered t = true) :
    t.joinedHead ≠ "" ∧ headOf t.joinedInputs (ownKey t) = t.joinedHead := by sorry

/-- A read of `t`'s own current head stands for the inputs `t` needs now: it covered the joined head, and compared
those inputs (main's `ReadStands` at cybermonklabs/legion#9982's 22fa0ba1). -/
theorem readStands_spec {s : State} {t : Task} (h : readStands s t = true) :
    t.joinedHead ≠ "" ∧ headOf t.joinedInputs (ownKey t) = t.joinedHead ∧
      t.readComparedKnown = true ∧ t.readCompared = (readInputs s t).1 := by sorry

theorem passedHeadCurrent_spec {s : State} {t : Task} (h : passedHeadCurrent s t = true) :
    t.joinedHead ≠ "" ∧ headOf t.joinedInputs (ownKey t) = t.joinedHead := by sorry

/-- A loop whose every pass from `(none, ())` leaves with `some false` where `bad` names its element, and goes on with
`(none, ())` where it does not, leaves with `some false` or ends with `(none, ())` after no bad element. -/
theorem forIn_early {α : Type} (l : List α) (f : α → Option Bool × Unit → Id (ForInStep (Option Bool × Unit)))
    (bad : α → Bool)
    (hf : ∀ a ∈ l, f a (none, ()) =
      if bad a = true then pure (ForInStep.done (some false, ())) else pure (ForInStep.yield (none, ()))) :
    Id.run (forIn l ((none : Option Bool), ()) f) = (some false, ()) ∨
      (Id.run (forIn l ((none : Option Bool), ()) f) = (none, ()) ∧ ∀ a ∈ l, bad a = false) := by sorry

theorem joinedCurrent_spec {tasks : List Task} {t : Task} (h : joinedCurrent tasks t = true) :
    (joinInputs tasks t).2 = true ∧
      ∀ i ∈ (joinInputs tasks t).1, t.joinedHead = i.head ∨ headOf t.joinedInputs i.key = i.head := by sorry

/-- What `heldAttestationHeads`' loop refuses an attestation for: it reads the attestation (not its first or second
`continue`) and the task's join holds neither the head it read as the task's own head nor under its key. -/
def headBad (s : State) (t : Task) (a : Attestation) : Bool :=
  !(!(implementationInputs s.tasks t).contains a.task || a.verdict != VerdictPass || reads s.tasks a.attester t.id) &&
    !(!(taskOf s.tasks a.task).2 || (taskOf s.tasks a.task).1.passedHead != a.sourceHead) &&
    (t.joinedHead != a.readHead && headOf t.joinedInputs (attestationKey a) != a.readHead)

theorem heldAttestationHeads_spec {s : State} {t : Task} (h : heldAttestationHeads s t = true) :
    ∀ a ∈ s.evidence, a.task ∈ implementationInputs s.tasks t → a.verdict = VerdictPass →
      reads s.tasks a.attester t.id = false → (taskOf s.tasks a.task).2 = true →
      (taskOf s.tasks a.task).1.passedHead = a.sourceHead →
      t.joinedHead = a.readHead ∨ headOf t.joinedInputs (attestationKey a) = a.readHead := by sorry

/-- The fence of a task that implements or merges holds each head `heldAttestationHeads` reads. -/
theorem containsAttestationHeads_spec {s : State} {t : Task} (h : containsAttestationHeads s t = true)
    (hf : (implements t || merges t) = true) :
    ∀ a ∈ s.evidence, a.task ∈ implementationInputs s.tasks t → a.verdict = VerdictPass →
      reads s.tasks a.attester t.id = false → (taskOf s.tasks a.task).2 = true →
      (taskOf s.tasks a.task).1.passedHead = a.sourceHead →
      t.joinedHead = a.readHead ∨ headOf t.joinedInputs (attestationKey a) = a.readHead := by sorry

/-- The gate of the settle and of the merge reads `ReadFound`: a task whose attestation is complete has a read of its
own current head standing, which found every input its attesters need. -/
theorem readFound_of_complete {s : State} {T : Task} (h : AttestationComplete s T) : ReadFound s T := by sorry

/-! ## What `ReadFound` reads -/

theorem implementationInputs_needs {ts : List Task} {t u : Task} (h : t.needs = u.needs) :
    implementationInputs ts t = implementationInputs ts u := by sorry

theorem joinInputs_needs {ts : List Task} {t u : Task} (h : t.needs = u.needs) :
    joinInputs ts t = joinInputs ts u := by sorry

theorem visitReads_view {a b : List Task} (h : a.map view = b.map view) («to» : String) :
    ∀ (fuel : Nat) (id : String) (seen : List String),
      visitReads a «to» fuel id seen = visitReads b «to» fuel id seen
  := by sorry

theorem reads_view {a b : List Task} (h : a.map view = b.map view) («from» «to» : String) :
    reads a «from» «to» = reads b «from» «to» := by sorry

/-- `ReadFound` reads the tasks' views, the evidence, and the id, needs, line and record of the task. -/
theorem ReadFound.congr {a b : State} {T U : Task} (hv : a.tasks.map view = b.tasks.map view)
    (he : a.evidence = b.evidence) (hid : T.id = U.id) (hn : T.needs = U.needs) (hj : T.joinedHead = U.joinedHead)
    (hi : T.joinedInputs = U.joinedInputs) (hl : T.line = U.line) (h : ReadFound a T) : ReadFound b U := by sorry

theorem finished_fields (s : State) (T : Task) :
    (finished s T).id = T.id ∧ (finished s T).needs = T.needs ∧ (finished s T).joinedHead = T.joinedHead ∧
      (finished s T).joinedInputs = T.joinedInputs := by sorry

theorem finished_line (s : State) (T : Task) : (finished s T).line = T.line := by sorry

/-! ## The finish and the merge's gate -/

/-- Every task `x` holds done that `st` does not reads `ReadFound` in `x`. -/
def FinishInv (st x : Stepping) : Prop :=
  ∀ j, (x.s.tasks.getD j default).state = TaskDone → (st.s.tasks.getD j default).state ≠ TaskDone →
    ReadFound x.s (x.s.tasks.getD j default)

theorem finishInv_finishPass (st x : Stepping) (hx : FinishInv st x) : FinishInv st (finishPass x) := by sorry

/-- The copy's finish, the settle's (doc.go lines 651-652) and the merge's gate's: from every stepping, each task it
makes done has a read of its own current head standing, which found every input its attesters need. A pass's carried
inputs and a pull request merged at the head finish no task. -/
theorem finishAttested_reads_own_head : FinishesOnOwnHeadRead finishAttested := by sorry

/-- The merge's gate (doc.go lines 562-569), which attests the task that merges: where the copy's `mergeAttested` lets
the task at `ti` through, that task, as the gate reads it after the finish, has a read of its own current head
standing, which found every input its attesters need, or its work is on main: it stands as merged at its gate
(LEGION's decision of 2026-12-17 04:13Z, the spec's R7 and R24 at v104 and v105), the one case in which a merged pull
request lets a task through the gate. -/
theorem gate_opens_on_own_head_read (st : Stepping) (ti : Nat) (h : (mergeAttested st ti).1 = true) :
    onMain ((finishAttested st).s.tasks.getD ti default) = true ∨
      ReadFound (finishAttested st).s ((finishAttested st).s.tasks.getD ti default) := by sorry

/-- #9982's third case as the finish's input: the read of `head-c` found `a`. -/
def holdingCase : Stepping :=
  { s := Witnesses.OwnHeadRead.withC Witnesses.OwnHeadRead.holding PullRequestMerged, effects := [], «at» := 0 }

/-- #9982's first case as the finish's input: `c`'s pull request merged at `head-c`, no read of it. -/
def unreadCase : Stepping :=
  { s := Witnesses.OwnHeadRead.withC Witnesses.OwnHeadRead.carried PullRequestMerged, effects := [], «at» := 0 }

/-- The statement's case occurs: on `holdingCase` the finish makes `c` done, and `c` was passed; on `unreadCase` it
leaves `c` passed. -/
theorem finishAttested_reads_own_head_coverage :
    ((finishAttested holdingCase).s.tasks.getD 1 default).state = TaskDone ∧
    (holdingCase.s.tasks.getD 1 default).state = TaskPassed ∧
    ((finishAttested unreadCase).s.tasks.getD 1 default).state = TaskPassed := by sorry

end OwnHeadRead

end Workflow

end ProgressLine
