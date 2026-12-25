import Cores.ProgressLine.Workflow.ProgressSelfCoveredStep

namespace ProgressLine
open _root_.Workflow

/-!
# The inductive form of `SelfCovered`: the moves of the step (INFRA-6532)

The functions of the step that move a task, walked with the frame `KS` of `ProgressSelfCoveredStep.lean`:

* a move on (`moveOn`) keeps the frame where the task it moves holds its own current pass at its place where its
  attestation reads it there (`MoveOK`): the pass it leaves behind; its record of a pass changes a passed head only at
  the task's last implementation, where no attesting place is behind it (`KS.passAttested`);
* a wait for attestation (`waitAttestation`) asks the same (`KS.waitAttestation`);
* a return (`returnWork`) goes back to a place not after the task's own (`returnPlace_le`), a failed input's return
  (`returnInput`) to its last implementation, where no attesting place is behind it, and a rejoin moves a task that
  implements nothing;
* the settle of the attestations (`settleAttestations`) moves on only a task that waits for its attestation, whose own
  place is behind it (`KS.settleStep`, read on the stepping `settleAt` reaches it with, `MainGate.settleAt_from`).
-/

namespace Workflow

namespace SelfCovStep

open Progress DoneOnly

set_option linter.unusedSimpArgs false

/-! ## The places of a line -/

/-- A place where a step stands is the place `k + 1` of the line for some `k` below its length. -/
theorem place_of_ok {t : Task} {p : Int64} (hN : t.line.length < 2 ^ 62) (h : (stepAt t p).2 = true) :
    ∃ k, k < t.line.length ∧ p = Int64.ofNat (k + 1) := by sorry

/-- The own current pass at a place behind a task, read off its clause. -/
theorem own_of_behind {ev : List Attestation} {att : Bool} {u : Task} {p : Int64} (hc : SelfClause ev att u)
    (hN : u.line.length < 2 ^ 62) (himp : implements u = true) (ha : AttAt att u p) (hb : Behind u p) :
    OwnAt ev u p := by sorry

/-- The lines of the tasks of a stepping from `a`. -/
theorem KS.line {a x : Stepping} (hF : SelfFrame a.s) (h : KS a x) (i : Nat) :
    (x.s.tasks.getD i default).line.length < 2 ^ 62 ∧
      ∀ step ∈ (x.s.tasks.getD i default).line, step.attests = true → step.implements = false ∧
        (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
          step.phase = StepPhase ∧ isLegionRole step.role = false) := by sorry

theorem TaskOK.lineOf {a : State} {i : Nat} {T : Task} (hF : SelfFrame a) (hT : TaskOK a i T) :
    T.line.length < 2 ^ 62 ∧ ∀ step ∈ T.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false) := by sorry

/-! ## A move on -/

/-- What the move on of the task at `ti` of `x` (a stepping from `a`) reads: where the task implements and its
attestation reads its place, its own current pass there in `a`'s evidence. -/
def MoveOK (a x : Stepping) (ti : Nat) : Prop :=
  implements (x.s.tasks.getD ti default) = true →
    AttAt a.s.attests (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» →
    OwnAt a.s.evidence (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»

/-- A task its clause holds at its own place (passed, or waiting for its attestation) may move on. -/
theorem MoveOK.of_behind {a x : Stepping} {ti : Nat} (hF : SelfFrame a.s) (h : KS a x)
    (hb : Behind (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at») : MoveOK a x ti := by sorry

/-- A task that implements nothing may move on. -/
theorem MoveOK.nonImpl {a x : Stepping} {ti : Nat} (h : implements (x.s.tasks.getD ti default) = false) :
    MoveOK a x ti := by sorry

/-- `MoveOK` reads the id, line, place and passed head of the task: a passed head the same where it implements and
its place is attested. -/
theorem MoveOK.transfer {a x y : Stepping} {ti : Nat} (hm : MoveOK a x ti)
    (hid : (y.s.tasks.getD ti default).id = (x.s.tasks.getD ti default).id)
    (hl : (y.s.tasks.getD ti default).line = (x.s.tasks.getD ti default).line)
    (hat : (y.s.tasks.getD ti default).«at» = (x.s.tasks.getD ti default).«at»)
    (hp : implements (x.s.tasks.getD ti default) = true →
      AttAt a.s.attests (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» →
      (y.s.tasks.getD ti default).passedHead = (x.s.tasks.getD ti default).passedHead) : MoveOK a y ti := by sorry

/-- `MoveOK` of a stepping whose task at `ti` is written with its id, line and place, and its passed head where its
place is attested. -/
theorem MoveOK.transfer_set {a x : Stepping} {ti : Nat} {T : Task} (hm : MoveOK a x ti)
    (hid : T.id = (x.s.tasks.getD ti default).id) (hl : T.line = (x.s.tasks.getD ti default).line)
    (hat : T.«at» = (x.s.tasks.getD ti default).«at»)
    (hp : implements (x.s.tasks.getD ti default) = true →
      AttAt a.s.attests (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» →
      T.passedHead = (x.s.tasks.getD ti default).passedHead) :
    MoveOK a { x with s.tasks := putTask x.s.tasks ti T } ti := by sorry

/-- A task at its last implementation, waiting for no attestation, has no attesting place behind it: its place
attests nothing, places before it are before its last implementation, and where it passed it stands at its line's end,
which is its last implementation. -/
theorem not_behind_last {att : Bool} {T : Task} (hN : T.line.length < 2 ^ 62)
    (hA : ∀ step ∈ T.line, step.attests = true → step.implements = false)
    (hat : T.«at» = lastImplementation T) (hw : T.wait ≠ WaitAttestation)
    (hpass : T.state = TaskPassed → Int64.ofNat T.line.length < T.«at» + 1)
    {k : Nat} (hk : k < T.line.length) (ha : AttAt att T (Int64.ofNat (k + 1))) : ¬ Behind T (Int64.ofNat (k + 1)) := by sorry

/-- What `passAttested`'s record of the pass (`SettleFrame.passRecorded`) writes: the task's passed head, only where it
waits for no attestation and stands at its last implementation or implements nothing, and its joined head; nothing it
reads else, and nothing where its wait is unchanged. -/
theorem passRecorded_spec (st : Stepping) (ti : Nat) :
    (SettleFrame.passRecorded st ti).1.id = (st.s.tasks.getD ti default).id ∧
    (SettleFrame.passRecorded st ti).1.line = (st.s.tasks.getD ti default).line ∧
    (SettleFrame.passRecorded st ti).1.needs = (st.s.tasks.getD ti default).needs ∧
    (SettleFrame.passRecorded st ti).1.state = (st.s.tasks.getD ti default).state ∧
    (SettleFrame.passRecorded st ti).1.«at» = (st.s.tasks.getD ti default).«at» ∧
    (SettleFrame.passRecorded st ti).1.wait = (st.s.tasks.getD ti default).wait ∧
    (SettleFrame.passRecorded st ti).1.joinedInputs = (st.s.tasks.getD ti default).joinedInputs ∧
    ((SettleFrame.passRecorded st ti).1.passedHead = (st.s.tasks.getD ti default).passedHead ∨
      ((st.s.tasks.getD ti default).wait ≠ WaitAttestation ∧
        ((st.s.tasks.getD ti default).«at» = lastImplementation (st.s.tasks.getD ti default) ∨
          implements (st.s.tasks.getD ti default) = false))) ∧
    ((SettleFrame.passRecorded st ti).2 = false →
      (SettleFrame.passRecorded st ti).1 = st.s.tasks.getD ti default ∧ (st.s.tasks.getD ti default).wait = "") := by sorry

/-- The task the record of the pass leaves may stand at its index. -/
theorem passRecorded_ok {a x : Stepping} {ti : Nat} (hF : SelfFrame a.s) (h : KS a x) :
    TaskOK a.s ti (SettleFrame.passRecorded x ti).1 := by sorry

/-! ## No attesting place after the merge's gate -/

/-- Where the task at `ti` implements, no place its attestation reads comes after its place. -/
def NoAttAfter (a x : Stepping) (ti : Nat) : Prop :=
  implements (x.s.tasks.getD ti default) = true → ∀ p, (x.s.tasks.getD ti default).«at» < p →
    ¬ AttAt a.s.attests (x.s.tasks.getD ti default) p

theorem NoAttAfter.nonImpl {a x : Stepping} {ti : Nat} (h : implements (x.s.tasks.getD ti default) = false) :
    NoAttAfter a x ti := by sorry

theorem NoAttAfter.transfer {a x y : Stepping} {ti : Nat} (hn : NoAttAfter a x ti)
    (hl : (y.s.tasks.getD ti default).line = (x.s.tasks.getD ti default).line)
    (hat : (y.s.tasks.getD ti default).«at» = (x.s.tasks.getD ti default).«at») : NoAttAfter a y ti := by sorry

theorem le_cases {a b : Int64} (h : a ≤ b) : a < b ∨ a = b := by sorry

theorem ok_of_step {t : Task} {p : Int64} (h : isStepPlace t p = true) : (stepAt t p).2 = true := by sorry

/-- An attesting place is a step place: an attesting step is a testing, reviewing or plan role's step. -/
theorem att_step {att : Bool} {t : Task} {p : Int64}
    (hA : ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false)) (h : AttAt att t p) : isStepPlace t p = true := by sorry

theorem ofNat_succ {n : Nat} (h : n + 1 < 2 ^ 63) : Int64.ofNat n + 1 = Int64.ofNat (n + 1) := by sorry

/-- **No step place after the merge's gate**: on a line whose step places come first, a task at a step place whose next
place is none has no step place after it. -/
theorem no_step_after {u : Task} (hN : u.line.length < 2 ^ 62) (hs : StepsFirst u) (h1 : isStepPlace u u.«at» = true)
    (h2 : isStepPlace u (u.«at» + 1) = false) : ∀ p, u.«at» < p → isStepPlace u p = false := by sorry

/-- **No attesting place after the merge's gate**: a task at its line's last step place before the retro and the merge
has no place its attestation reads after its place. -/
theorem noAttAfter_of_last {a x : Stepping} {ti : Nat} (hF : SelfFrame a.s) (h : KS a x)
    (hls : SettleFrame.lastStepOf (x.s.tasks.getD ti default) = true) : NoAttAfter a x ti := by sorry

/-- A wait for attestation keeps the frame where the waiting task holds its own current pass at its place where its
attestation reads it there (`MoveOK`): the place it waits at is behind it. -/
theorem KS.waitAttestation {a x : Stepping} {ti : Nat} (h : KS a x) (hm : MoveOK a x ti) (hn : NoAttAfter a x ti) :
    KS a (waitAttestation x ti) := by sorry

theorem doneOrSame_fields {x y : Task} (h : SettleFrame.DoneOrSame x y) :
    y.id = x.id ∧ y.line = x.line ∧ y.«at» = x.«at» ∧ y.passedHead = x.passedHead := by sorry

/-- **The record of the pass and the merge's gate** (`passAttested`) keep the frame where the task holds its own
current pass at its place; where the task does not wait at the gate, it leaves it waiting for nothing, still holding
that pass. -/
theorem KS.passAttested {a x : Stepping} {ti : Nat} (hF : SelfFrame a.s) (h : KS a x) (hm : MoveOK a x ti) :
    KS a (Workflow.passAttested x ti).2 ∧ ((Workflow.passAttested x ti).1 = false →
      MoveOK a (Workflow.passAttested x ti).2 ti ∧
      (ti < x.s.tasks.length → ((Workflow.passAttested x ti).2.s.tasks.getD ti default).wait = "")) := by sorry

/-- The task at its index after a move on's pass is entered at that index. -/
theorem EnterOK.of_at {a y : Stepping} {ti : Nat} {T : Task} (hy : KS a y) (hti : ti < y.s.tasks.length)
    (hT : TaskOK a.s ti T) (hid : T.id = (y.s.tasks.getD ti default).id) : EnterOK a T := by sorry

/-- The task a move on makes passed or done at its line's end keeps the clause: each attesting place of its line is
before its place, or its place, where it holds its own current pass. -/
theorem TaskOK.doneState {a s' : State} {ti : Nat} {u : Task} (hF : SelfFrame a) (hT : TaskOK a ti u)
    (hm : implements u = true → AttAt a.attests u u.«at» → OwnAt a.evidence u u.«at»)
    (hgt : u.«at» + 1 > Int64.ofNat u.line.length) : TaskOK a ti { u with state := doneState s' u } := by sorry

/-- The task a move on moves to its next place keeps the clause: the place it leaves is behind it, and it holds its
own current pass there. -/
theorem TaskOK.atSucc {a : State} {ti : Nat} {u : Task} (hF : SelfFrame a) (hT : TaskOK a ti u)
    (hm : implements u = true → AttAt a.attests u u.«at» → OwnAt a.evidence u u.«at»)
    (hle : ¬ (u.«at» + 1 > Int64.ofNat u.line.length)) (hw : u.wait = "") :
    TaskOK a ti { u with «at» := u.«at» + 1 } := by sorry

/-- **A move on keeps the frame** where the task it moves holds its own current pass at its place where its
attestation reads it there (`MoveOK`). -/
theorem KS.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (hF : SelfFrame a.s)
    (h : KS a x) (hm : MoveOK a x ti) (hti : ti < x.s.tasks.length) : KS a (moveOn x ti c n w) := by sorry

/-! ## The returns -/

theorem getD_id_of {l m : List Task} (h : l.map (·.id) = m.map (·.id)) (i : Nat) :
    (l.getD i default).id = (m.getD i default).id := by sorry

/-- A return goes back no later than the task's place: to the place the report names (before the task's place), the
first implementation before it, or its own place. -/
theorem returnPlace_le {u : Task} {rt : Int64} (hN : u.line.length < 2 ^ 62) (hrt : 0 < rt → rt ≤ u.«at») :
    returnPlace u rt ≤ u.«at» := by sorry

/-- A task sent back, not passed, waiting for nothing, at a place not after its own, keeps the clause. -/
theorem TaskOK.backTo {a : State} {ti : Nat} {u T : Task} (hT : TaskOK a ti u) (hsh : shape T = shape u)
    (hj : T.joinedInputs = u.joinedInputs) (hp : T.passedHead = u.passedHead) (hst : T.state = u.state)
    (hnp : u.state ≠ TaskPassed) (hw : T.wait = "") (hat : T.«at» ≤ u.«at») : TaskOK a ti T := by sorry

/-- A task at its last implementation, running and waiting for nothing, may stand anywhere its shape does. -/
theorem TaskOK.atLast {a : State} {i : Nat} {u T : Task} (hT : TaskOK a i u) (hsh : shape T = shape u)
    (hj : T.joinedInputs = u.joinedInputs) (hst : T.state = TaskRunning) (hw : T.wait = "")
    (hat : T.«at» = lastImplementation T) : TaskOK a i T := by sorry

/-- A task that implements nothing may stand anywhere its shape does. -/
theorem TaskOK.nonImpl {a : State} {i : Nat} {u T : Task} (hT : TaskOK a i u) (hsh : shape T = shape u)
    (hj : T.joinedInputs = u.joinedInputs) (himp : implements u = false) : TaskOK a i T := by sorry

theorem getD_of_ge {l : List Task} {i : Nat} (h : l.length ≤ i) : l.getD i default = default := by sorry

/-- A failed input the return sends back is a task of the list: past it, the zero task is not revocable. -/
theorem index_of_revocable {l : List Task} {id : String} (h : revocable (l.getD (taskIndex l id).1 default) = true) :
    (taskIndex l id).1 < l.length := by sorry

/-- A task with an implementing place is a task of the list. -/
theorem index_of_lastImpl {l : List Task} {id : String} (h : lastImplementation (l.getD (taskIndex l id).1 default) ≠ 0) :
    (taskIndex l id).1 < l.length := by sorry

theorem KS.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : KS a p) : KS a (returnInputStep p t row carried id) := by sorry

theorem KS.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KS a p)
    (h0 : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0) :
    KS a (returnMoved p id why) := by sorry

/-- A failed input's return (`returnInput`) to its last implementation, its index a task of the list. -/
theorem KS.returnInput {a x : Stepping} {id : String} {place : Int64} {why : FailedInput} {c : Handoff}
    (h : KS a x) (hi : (taskIndex x.s.tasks id).1 < x.s.tasks.length)
    (hp : place = lastImplementation (x.s.tasks.getD (taskIndex x.s.tasks id).1 default)) :
    KS a (returnInput x id place why c) := by sorry

/-- A rejoin of a task that implements leaves the stepping as it was. -/
theorem rejoin_impl {x : Stepping} {ti : Nat} (hi : implements (x.s.tasks.getD ti default) = true) :
    Workflow.rejoinAttester x ti = x := by sorry

/-- A rejoin moves a task that implements nothing. -/
theorem KS.rejoinAttester {a x : Stepping} {ti : Nat} (h : KS a x) : KS a (Workflow.rejoinAttester x ti) := by sorry

/-- The return of attested work: its task waits for its attestation (it implements nothing), and each revocable failed
input goes back to its last implementation (`returnAttested_input_trace`, `ProofsReturn.lean`). -/
theorem KS.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} (h : KS a x) :
    KSP a (returnAttested x ti c) := by sorry

/-- Where `returnAttested` returns nothing, it leaves the stepping as it was. -/
theorem returnAttested_false {x : Stepping} {ti : Nat} {c : Handoff} (h : (returnAttested x ti c).1 = false) :
    (returnAttested x ti c).2 = x := by sorry

/-- **A return keeps the frame** where its task has not passed and the place a report names is not after its own. -/
theorem KS.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String} {n : Notice}
    {w : StepRecord} (hF : SelfFrame a.s) (h : KS a x) (hti : ti < x.s.tasks.length)
    (hnp : (x.s.tasks.getD ti default).state ≠ TaskPassed)
    (hrt : 0 < rt → rt ≤ (x.s.tasks.getD ti default).«at») : KS a (Workflow.returnWork x ti rt c reason n w) := by sorry

theorem KS.returnInputs {a x : Stepping} {ids : List String} {base : FailedInput} {c : Handoff} (h : KS a x) :
    KS a (returnInputs x ids base c) := by sorry

theorem KS.reenterReview {a x : Stepping} {ti : Nat} (h : KS a x) : KS a (reenterReview x ti) := by sorry

theorem KS.releaseHeldRetro {a x : Stepping} (h : KS a x) : KS a (releaseHeldRetro x) := by sorry

/-- The settle's last pass returns or rejoins tasks. -/
theorem KS.returnLacking {a x : Stepping} (h : KS a x) : KS a (returnLacking x) := by sorry

/-! ## The settle of the attestations -/

/-- One task's settle (`SettleAttest.settleStep`): a rejoin, a review entered again, or a move on of a task that waits
for its attestation, which stands at its index as the settle read it, its own place behind it. -/
theorem KS.settleStep {a x : Stepping} {settled : State} {t : Task} (hF : SelfFrame a.s) (h : KS a x)
    (hfound : (taskIndex x.s.tasks t.id).2 = true)
    (hget : t.state = TaskRunning → t.wait = WaitAttestation →
      x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default = t) :
    KS a (SettleAttest.settleStep settled t x) := by sorry

/-- **One pass of the settle keeps the frame**: each task's settle reads it at its index as the finish left it, or made
done (`MainGate.settleAt_from`). -/
theorem KS.settlePass {a x : Stepping} (hF : SelfFrame a.s) (h : KS a x) : KS a (settlePass x) := by sorry

theorem KS.rerunDone {a x : Stepping} (h : KS a x) : KS a (rerunDone x) := by sorry

theorem KS.settlePassDone {a x : Stepping} (hF : SelfFrame a.s) (h : KS a x) : KS a (settlePassDone x) := by sorry

/-- **The settle of the attestations keeps the frame.** -/
theorem KS.settleAttestations {a x : Stepping} (hF : SelfFrame a.s) (h : KS a x) : KS a (settleAttestations x) := by sorry

end SelfCovStep

end Workflow

end ProgressLine
