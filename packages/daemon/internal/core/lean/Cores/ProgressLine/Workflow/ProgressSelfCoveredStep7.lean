import Cores.ProgressLine.Workflow.ProgressSelfCoveredStep6

namespace ProgressLine
open _root_.Workflow

/-!
# The inductive form of `SelfCovered`: the engine's review handler and round settle (INFRA-6532)

The engine's moves (`ReviewHandler.lean`) keep the frame `KS`: its finish makes passed tasks done
(`KF.engineFinishPass`) and keeps each task's id, line, place and passed head (`fk`); its move on (`engineMoveOn`, read
through `engineMoveOn_eq`) records the pass's head only at the last implementation or of a task that implements nothing
(`emHead_spec`), waits at the merge's gate only at the line's last step place (`NoAttAfter`), and moves the task on
where its own current pass stands at its place; its returns go back to an earlier place or a last implementation. So
the settle of a review round (`engineSettleReview`) keeps `SelfFrame` where the round's task is open in it and, where
it implements and its attestation reads its place, the evidence's own row there is no newer than its reviewer's run
(`RoundFreshAt`): its approval then writes that task's own current pass (`approve_own`).
-/

namespace Workflow

namespace SelfCovStep

open Progress DoneOnly

set_option linter.unusedSimpArgs false

/-! ## Results of moves that may err (`Option`; as `ProgressPassHead.lean:977-1023`) -/

namespace PassHead

/-- Every result of an `Option` computation meets `I`. -/
def Opt {α : Type} (I : α → Prop) (o : Option α) : Prop := ∀ x, o = some x → I x

theorem opt_pure {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (pure a) := by sorry

theorem opt_failure {α : Type} {I : α → Prop} : Opt I (failure : Option α) := by sorry

theorem opt_bind {α β : Type} {I : β → Prop} {J : α → Prop} {m : Option α} {k : α → Option β}
    (hm : Opt J m) (hk : ∀ a, J a → Opt I (k a)) : Opt I (m >>= k) := by sorry

theorem opt_ite {α : Type} {I : α → Prop} {c : Prop} [Decidable c] {a b : Option α} (ha : Opt I a)
    (hb : Opt I b) : Opt I (if c then a else b) := by sorry

theorem opt_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Option (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → Opt (fun r => I r.value) (f a b)) : Opt I (forIn l init f) := by sorry

theorem opt_mono {α : Type} {I J : α → Prop} {o : Option α} (h : Opt I o) (hIJ : ∀ x, I x → J x) : Opt J o := by sorry

theorem opt_failure_bind {α β : Type} {I : β → Prop} {k : α → Option β} : Opt I ((failure : Option α) >>= k) := by sorry

end PassHead
/-! ## The engine's functions that write no task, or one -/

theorem KS.keepCore {a b x : Stepping} (h : KS a x) : KS a (keepCore b x) := by sorry

theorem KS.arrived {a x : Stepping} (h : KS a x) : KS a (arrived x) := by sorry

theorem KS.seeReview {a x : Stepping} {v : ReviewFact} (h : KS a x) : KS a (seeReview x v) := by sorry

theorem KS.engineEnter {a x : Stepping} {ti : Nat} (h : KS a x) : KS a (engineEnter x ti) := by sorry

/-- A wait for attestation of the task at `ti` keeps the clause where it holds its own current pass at its place and no
place its attestation reads comes after it. -/
theorem TaskOK.waitAtt {a x : Stepping} {ti : Nat} (h : KS a x) (hm : MoveOK a x ti) (hn : NoAttAfter a x ti) :
    TaskOK a.s ti { x.s.tasks.getD ti default with wait := WaitAttestation } := by sorry

theorem KS.engineWait {a x : Stepping} {ti : Nat} (h : KS a x) (hm : MoveOK a x ti) (hn : NoAttAfter a x ti) :
    KS a (engineWait x ti) := by sorry

/-! ## The engine's finish keeps each task's id, line, place and passed head -/

/-- The fields of a task `MoveOK` and `NoAttAfter` read. -/
def fk (t : Task) : String × List LineStep × Int64 × String := (t.id, t.line, t.«at», t.passedHead)

theorem fk_getD {l m : List Task} (h : l.map fk = m.map fk) (i : Nat) :
    fk (l.getD i default) = fk (m.getD i default) := by sorry

theorem fk_fields {T U : Task} (h : fk T = fk U) :
    T.id = U.id ∧ T.line = U.line ∧ T.«at» = U.«at» ∧ T.passedHead = U.passedHead := by sorry

theorem MoveOK.of_fk {a x y : Stepping} {ti : Nat} (hm : MoveOK a x ti) (h : y.s.tasks.map fk = x.s.tasks.map fk) :
    MoveOK a y ti := by sorry

theorem NoAttAfter.of_fk {a x y : Stepping} {ti : Nat} (hn : NoAttAfter a x ti)
    (h : y.s.tasks.map fk = x.s.tasks.map fk) : NoAttAfter a y ti := by sorry

theorem map_put_fk {l : List Task} {i : Nat} {T : Task} (hk : fk T = fk (l.getD i default)) :
    (putTask l i T).map fk = l.map fk := by sorry

/-- `y` keeps the frame of `a`, and each task's id, line, place and passed head of `x`. -/
def KF (a x y : Stepping) : Prop := KS a y ∧ y.s.tasks.map fk = x.s.tasks.map fk

theorem KF.put {a x y : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KF a x y) (ht : S.tasks = putTask y.s.tasks i T) (he : S.evidence = y.s.evidence)
    (hat : S.attests = y.s.attests) (hT : TaskOK a.s i T) (hk : fk T = fk (y.s.tasks.getD i default)) :
    KF a x { s := S, effects := E, «at» := t } := by sorry

theorem keepCore_tasks (b x : Stepping) : (keepCore b x).s.tasks = x.s.tasks := by sorry

/-- **The engine's finish keeps each task's id, line, place and passed head**: it tells the attested heads, which write
no task, and makes a passed task done, which writes its state and its wait. -/
theorem KF.engineFinishPass {a x st : Stepping} (h : KF a x st) : KF a x (engineFinishPass st) := by sorry

theorem KF.engineFinishRounds {a x : Stepping} : ∀ {n : Nat} {st : Stepping}, KF a x st →
    KF a x (engineFinishRounds n st)
  := by sorry

theorem KF.engineFinishAttested {a x st : Stepping} (h : KF a x st) : KF a x (engineFinishAttested st) := by sorry

/-- **The engine's gate keeps each task's id, line, place and passed head**: it finishes and reads. -/
theorem KF.engineMergeAttested {a x : Stepping} {ti : Nat} (h : KS a x) :
    KF a x (engineMergeAttested x ti).2 := by sorry

/-! ## The engine's move on -/

/-- Whether the head `engineMoveOn` records is the task's pull request's (`ReviewHandler.lean:357-359`). -/
def emHeadCond (row : Row) (u : Task) : Bool :=
  ((if decisionHeld row.decision = true then row.decision.head else row.commit) == "" && u.pullState != "")

/-- Whether `engineMoveOn` records the pass's head as the task's passed head (`ReviewHandler.lean:360-361`). -/
def emImplCond (u : Task) : Bool := (u.«at» == lastImplementation u || !implements u)

/-- Where `engineMoveOn` records the pass's head (`ReviewHandler.lean:356`). -/
def emRecordCond (x : Stepping) (u : Task) : Bool :=
  x.s.attests && isStepPlace u u.«at» && u.wait != WaitAttestation &&
    (u.«at» == lastImplementation u || isStepPlace u u.«at» && !isStepPlace u (u.«at» + 1))

/-- `engineMoveOn`'s move after the gate (`ReviewHandler.lean:369-374`). -/
def emTail (y : Stepping) (ti : Nat) : Option Stepping :=
  if (y.s.tasks.getD ti default).«at» + 1 > Int64.ofNat (y.s.tasks.getD ti default).line.length then
    pure (arrived { y with s.tasks := putTask y.s.tasks ti { y.s.tasks.getD ti default with
      state := doneState y.s (y.s.tasks.getD ti default), wait := "" } })
  else pure (engineEnter (arrived { y with s.tasks := putTask y.s.tasks ti { y.s.tasks.getD ti default with
      «at» := (y.s.tasks.getD ti default).«at» + 1, wait := "" } }) ti)

/-- `engineMoveOn`'s gate and move (`ReviewHandler.lean:452-462`), its task `t` as recorded, `u` as it stood: the
engine's gate answers a pair, so the move reads it and goes on. -/
def emGate (y : Stepping) (t u : Task) (ti : Nat) : Option Stepping :=
  if (y.s.attests && merges t && (isStepPlace u u.«at» && !isStepPlace u (u.«at» + 1)) &&
      decide (t.«at» < Int64.ofNat t.line.length)) = true then
    (if (!(engineMergeAttested y ti).1) = true then pure (engineWait (engineMergeAttested y ti).2 ti)
      else emTail (engineMergeAttested y ti).2 ti)
  else emTail y ti

/-- The task whose fields `TaskOK` reads are another's, its passed head the same or written where the other waits for no
attestation and stands at its last implementation or implements nothing, keeps `TaskOK`. -/
theorem TaskOK.headSet {a : State} {i : Nat} {u T : Task} (hF : SelfFrame a) (hT : TaskOK a i u)
    (hid : T.id = u.id) (hl : T.line = u.line) (hn : T.needs = u.needs) (hst : T.state = u.state)
    (hat : T.«at» = u.«at») (hw : T.wait = u.wait) (hj : T.joinedInputs = u.joinedInputs)
    (he : T.endedUnmerged = u.endedUnmerged)
    (hp : T.passedHead = u.passedHead ∨
      (u.wait ≠ WaitAttestation ∧ (u.«at» = lastImplementation u ∨ implements u = false))) : TaskOK a i T := by sorry

/-- The task a move on makes passed or done, waiting for nothing, keeps the clause. -/
theorem TaskOK.doneW {a s' : State} {ti : Nat} {u : Task} (hF : SelfFrame a) (hT : TaskOK a ti u)
    (hm : implements u = true → AttAt a.attests u u.«at» → OwnAt a.evidence u u.«at»)
    (hgt : u.«at» + 1 > Int64.ofNat u.line.length) :
    TaskOK a ti { u with state := Workflow.doneState s' u, wait := "" } := by sorry

/-- The task a move on moves to its next place, waiting for nothing, keeps the clause. -/
theorem TaskOK.succW {a : State} {ti : Nat} {u : Task} (hF : SelfFrame a) (hT : TaskOK a ti u)
    (hm : implements u = true → AttAt a.attests u u.«at» → OwnAt a.evidence u u.«at»)
    (hle : ¬ (u.«at» + 1 > Int64.ofNat u.line.length)) :
    TaskOK a ti { u with «at» := u.«at» + 1, wait := "" } := by sorry

theorem KS.emTail {a y : Stepping} {ti : Nat} (hF : SelfFrame a.s) (h : KS a y) (hm : MoveOK a y ti) :
    PassHead.Opt (KS a) (emTail y ti) := by sorry

theorem KS.emGate {a y : Stepping} {t u : Task} {ti : Nat} (hF : SelfFrame a.s) (h : KS a y) (hm : MoveOK a y ti)
    (hn : (isStepPlace u u.«at» && !isStepPlace u (u.«at» + 1)) = true → NoAttAfter a y ti) :
    PassHead.Opt (KS a) (emGate y t u ti) := by sorry

/-- The engine's gate and move after it records the pass's head on the task at `ti` (any task `T` whose fields the
walk reads are the task's, its passed head the same or written where it waits for no attestation and stands at its
last implementation or implements nothing). -/
theorem KS.recordGate {a x : Stepping} {ti : Nat} {T : Task} (hF : SelfFrame a.s) (h : KS a x)
    (hm : MoveOK a x ti)
    (hnX : (isStepPlace (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» &&
      !isStepPlace (x.s.tasks.getD ti default) ((x.s.tasks.getD ti default).«at» + 1)) = true → NoAttAfter a x ti)
    (hid : T.id = (x.s.tasks.getD ti default).id) (hl : T.line = (x.s.tasks.getD ti default).line)
    (hn : T.needs = (x.s.tasks.getD ti default).needs) (hst : T.state = (x.s.tasks.getD ti default).state)
    (hat : T.«at» = (x.s.tasks.getD ti default).«at») (hw : T.wait = (x.s.tasks.getD ti default).wait)
    (hj : T.joinedInputs = (x.s.tasks.getD ti default).joinedInputs)
    (he : T.endedUnmerged = (x.s.tasks.getD ti default).endedUnmerged)
    (hp : T.passedHead = (x.s.tasks.getD ti default).passedHead ∨
      ((x.s.tasks.getD ti default).wait ≠ WaitAttestation ∧
        ((x.s.tasks.getD ti default).«at» = lastImplementation (x.s.tasks.getD ti default) ∨
          implements (x.s.tasks.getD ti default) = false))) :
    PassHead.Opt (KS a)
      (SelfCovStep.emGate { x with s.tasks := putTask x.s.tasks ti T } T (x.s.tasks.getD ti default) ti) := by sorry

/-- **The engine's move on keeps the frame** where the task holds its own current pass at its place where its
attestation reads it there (`MoveOK`): each of its branches is a gate and move (`emGate`) on the task as it stood or as
its head was recorded (`KS.recordGate`). -/
theorem KS.engineMoveOn {a x : Stepping} {ti : Nat} {row : Row} (hF : SelfFrame a.s) (h : KS a x)
    (hm : MoveOK a x ti) : PassHead.Opt (KS a) (engineMoveOn x ti row) := by sorry

/-! ## The engine's returns -/

/-- Two steppings of one walk hold each task's line: both keep the reference's shapes. -/
theorem KS.line_eq {a x z : Stepping} (hx : KS a x) (hz : KS a z) (i : Nat) :
    (z.s.tasks.getD i default).line = (x.s.tasks.getD i default).line := by sorry

/-- A rejoin of an attester that implements nothing moves a task that implements nothing, or waits at its place. -/
theorem KS.engineRejoinAttester {a x : Stepping} {ti : Nat} (h : KS a x)
    (himp : implements (x.s.tasks.getD ti default) = false) : KS a (engineRejoinAttester x ti) := by sorry

theorem KS.engineReturnAttested {a x : Stepping} {ti : Nat} {row : Row} (h : KS a x)
    (himp : implements (x.s.tasks.getD ti default) = false) : PassHead.Opt (KS a) (engineReturnAttested x ti row) := by sorry

theorem KS.engineReturnWork {a x : Stepping} {ti : Nat} {row : Row} (hF : SelfFrame a.s) (h : KS a x)
    (hnp : (x.s.tasks.getD ti default).state ≠ TaskPassed) : PassHead.Opt (KS a) (engineReturnWork x ti row) := by sorry

/-- The engine's words on a failure that is main's write a told mark and a message, and no task or evidence. -/
theorem engineRejectionReturnsWork_frame {x : Stepping} {t : Task} {row : Row} {failed : List String} {other : Nat}
    (hF : SelfFrame x.s) : RP x (engineRejectionReturnsWork x t row failed other) := by sorry

/-- **The engine's rejection keeps the frame**: it writes a told mark, a message, and at most one row of evidence, a
fail of an attester that implements nothing (`ReviewHandler.lean:367-398`). -/
theorem engineRejected_frame {x : Stepping} {t : Task} {row : Row} {other : Nat} (hF : SelfFrame x.s)
    (ht : t ∈ x.s.tasks) : RP x (engineRejectedAttestation x t row other) := by sorry

/-! ## The settle of a review round -/

/-- A round the engine judges (any outcome but open) is of a task whose round is open (`ReviewHandler.lean:158-160`). -/
theorem open_of_round {s : State} {t : Task} {row : Row} {at' : Core.Time}
    (h : (engineReviewRound s t row at').outcome ≠ .roundOpen) : reviewRoundOpen t = true := by sorry

/-- A task whose round is open has not passed: a passed task stands in done for the engine (`enginePhaseAt`), and no
reviewer runs at a passed task (`engineReviewerRunsAt`). -/
theorem notPassed_of_open {t : Task} (h : reviewRoundOpen t = true) : t.state ≠ TaskPassed := by sorry

/-- The freshness the engine's approval of the task at `ti` reads: where it implements and its attestation reads its
place, the evidence's own row of it there is no newer than its reviewer's run. -/
def RoundFreshAt (s : State) (ti : Nat) : Prop :=
  implements (s.tasks.getD ti default) = true →
    AttAt s.attests (s.tasks.getD ti default) (s.tasks.getD ti default).«at» →
    FreshAt s.evidence (s.tasks.getD ti default) (s.tasks.getD ti default).«at»
      (entryRun s.runs (s.tasks.getD ti default).id (rolePlace (s.tasks.getD ti default) Reviewer) Reviewer).1.entry

/-- **The engine's settle of a review round keeps the frame** (`engineSettleReview`), where its task stands in the
list and its round is fresh (`RoundFreshAt`): a rejection writes a told mark, a message and at most one fail of an
attester that implements nothing, then returns the work of a task that has not passed; an approval writes passes at
their inputs' passed heads, its task's own where it implements and its place is attested (`approve_own`), then moves
on (`KS.engineMoveOn`). -/
theorem engineSettleReview_frame {x : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (hF : SelfFrame x.s) (hti : ti < x.s.tasks.length) (hfr : RoundFreshAt x.s ti) :
    PassHead.Opt (fun y => SelfFrame y.s) (engineSettleReview x ti row before said answered) := by sorry

end SelfCovStep

end Workflow

end ProgressLine
