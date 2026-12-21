import Cores.ProgressLine.Workflow.ProgressEntryAttest

namespace ProgressLine
open _root_.Workflow

/-!
# What the moves keep of the invariant within a fact

INFRA-6532. The `Step.lean` functions that move a task (`enter`, `moveOn`, `reenterReview`, `rerunDone`, `returnInput`,
`returnInputs`, `returnAttested`, `returnWork`), each with what it keeps of `InvAt` (`ProgressEntry.Keeps`) and `Grows`.

- `enter`: under `NoHolds` no hold is taken (`holdsStart_free`); the task, re-read with the view it was written with,
  accepts at an acceptance (an idle task at an acceptance carries it), waits for its busy agent (`waitAgent`), or enters
  ready (`enterReady`). Its exemption leaves the list. Its holds (`holdRetro`, `awaitChildren`,
  `rememberHeldRetroAgent`) only add effects and write tasks, so `enter` grows on every branch.
- `moveOn`: where the merge's gate holds the task, it waits for its attestation and carries it
  (`passAttested_held_keeps`, through `waitAttestation_keepsQ`); else at its line's end it is passed or done, waiting
  for nothing (carried), or it is put at its next place, a step since that place is not past its line's end
  (`stepAt_next`), and entered (`enter_keeps`). Its exemptions leave the list.
- `reenterReview` (R13's stale-pass rerun of a review): the task, running at its review step, is put waiting for
  nothing, its start exempt, and entered at its place (`enter_keeps`). Its exemptions leave the list.
- `rerunDone` (the rerun of the done attesters, first in each pass of the settle, on main or not since LEGION's
  2026-12-18 20:55Z): each of its steps is a rejoin (`rejoinAttester_keeps`, which reads no guard of the rerun).
- `returnInput`: the input is put running at the place, a step of its line, waiting for nothing, and entered moved
  back; marking its owed start failed (`oweFailedFrom`) keeps the effects' ids, and marking its held start failed
  (`setAgentWaitFailure`) keeps every held start, since `invalidAgentWait` reads no `start.failed`. Where no task has
  the id, `taskIndex` answers index 0 and the task there is returned; the exemptions of the absent id stand for no task
  (`Keeps.drop`).
- `returnInputs`: each input it returns has an implementation step at its last implementing place
  (`Rows.lastImplementation_spec` under the contract's bound on a line), so `returnInput_keeps` applies.
- `returnAttested`: where it returns failed inputs, the task waits for its attestation (carried: the plan attests and
  the task implements nothing) and its exemptions leave the list; the tells keep every field the invariant reads.
- `returnWork`: where `returnAttested` returns, as there; else the task is put running at its return place (a step:
  the named place, the first implementation step before it, or its own place) and entered moved back.
-/

namespace Workflow.ProgressEntry

open Workflow Progress

set_option linter.unusedSimpArgs false

/-! ## `enter` -/

theorem grows_holdRetro (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (n : Notice) :
    Grows st (holdRetro st ti t hold n) := by sorry

theorem grows_awaitChildren (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    Grows st (awaitChildren st ti t mb c n) := by sorry

theorem grows_rememberHeldRetroAgent (st : Stepping) (task : String) :
    Grows st (rememberHeldRetroAgent st task) := by sorry

theorem grows_holdsStart (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    Grows st (holdsStart st t mb c n).2 := by sorry

theorem grows_enterRest (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Grows st (enterRest st t mb c reason n) := by sorry

/-- `enter` only adds effects, on every branch, holds included. -/
theorem grows_enter (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Grows st (enter st t mb c reason n) := by sorry

/-- `enterRest` keeps the invariant: the task, idle at its step and exempt, accepts at an acceptance (carried by
the acceptance), waits for its busy agent, or enters ready; its exemption leaves the list. -/
theorem enterRest_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) {t : Task} (ht : st.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) (hP : (t.id, t.«at») ∈ P)
    (hocc : InvAt P st.s → ∀ o ∈ st.s.runningAgents, o.task ≠ t.id)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Keeps Q (enterRest st t mb c reason n) := by sorry

/-- `enter` keeps the invariant: under `NoHolds` no hold is taken, the task is re-read with its view, and
`enterRest` enters it; its exemption leaves the list. -/
theorem enter_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) {t : Task} (ht : st.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) (hP : (t.id, t.«at») ∈ P)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Keeps Q (enter st t mb c reason n) := by sorry

/-! ## Int64 facts of a place -/

theorem toInt_add_one {x : Int64} (h1 : 0 ≤ x.toInt) (h2 : x.toInt < 2 ^ 62) : (x + 1).toInt = x.toInt + 1 := by sorry

/-- A task at a step stands on a line of at least one step. -/
theorem len_pos_of_stepAt {t : Task} {p : Int64} (h : (stepAt t p).2 = true) : 0 < t.line.length := by sorry

/-- The place after a task's step, not past its line's end, is a step of its line. -/
theorem stepAt_next {t : Task} (hs : (stepAt t t.«at»).2 = true) (hN : t.line.length < 2 ^ 62)
    (hn : ¬ (Int64.ofNat t.line.length < t.«at» + 1)) : (stepAt t (t.«at» + 1)).2 = true := by sorry

/-! ## What a finished task carries -/

theorem doneState_cases (s : State) (t : Task) :
    doneState s t = TaskPassed ∧ s.attests = true ∨ doneState s t = TaskDone := by sorry

/-- A passed task that waits for nothing, at its line's end, on a plan that attests, carries all `Carried` asks. -/
theorem carried_passedTask (s : State) (u : Task) (hs : u.state = TaskPassed) (hw : u.wait = "")
    (hatt : s.attests = true) (hend : Int64.ofNat u.line.length < u.«at» + 1) (hlen : 0 < u.line.length) :
    Carried s u := by sorry

/-! ## `waitAttestation`, its task's exemption discharged -/

/-- `waitAttestation` keeps the invariant with the task's exemptions discharged: the task waits for its attestation,
running at its step on a plan that attests, merging if it implements, so it carries what it must. -/
theorem waitAttestation_keepsQ {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hstep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hatt : st.s.attests = true)
    (hmer : implements (st.s.tasks.getD ti default) = true → merges (st.s.tasks.getD ti default) = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) :
    Keeps Q (waitAttestation st ti) := by sorry

/-! ## `passAttested` where its gate holds -/

/-- Where the merge's gate holds the task, `passAttested` leaves it waiting for its attestation, carried: its
exemptions leave the list. -/
theorem passAttested_held_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true ∨
      (st.s.tasks.getD ti default).state = TaskPassed ∧
        Int64.ofNat (st.s.tasks.getD ti default).line.length < (st.s.tasks.getD ti default).«at» + 1 ∧
        0 < (st.s.tasks.getD ti default).line.length)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) :
    (passAttested st ti).1 = true → Keeps Q (passAttested st ti).2 := by sorry

/-! ## `moveOn` -/

theorem grows_tasks (E : Stepping) (ts : List Task) : Grows E { E with s.tasks := ts } := by sorry

/-- A return leaves the old place with that task and place exempt from the invariant. -/
theorem leftFrom_keeps {P : List (String × Int64)} {B : Stepping} (h : Keeps P B) (T : Task) (d : Int64) :
    Keeps ((T.id, T.«at») :: P) (leftFrom B T d) := by sorry

theorem grows_leftFrom (B : Stepping) (T : Task) (d : Int64) : Grows B (leftFrom B T d) := by sorry

/-- `moveOn` only adds effects. -/
theorem grows_moveOn (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord) :
    Grows st (moveOn st ti carried ended worked) := by sorry

/-- `moveOn` keeps the invariant: where the gate holds the task it waits for its attestation (carried); else at its
line's end it is passed or done, waiting for nothing (carried), or it enters its next step (`enter_keeps`). Its
exemptions leave the list. -/
theorem moveOn_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true ∨
      (st.s.tasks.getD ti default).state = TaskPassed ∧
        Int64.ofNat (st.s.tasks.getD ti default).line.length < (st.s.tasks.getD ti default).«at» + 1 ∧
        0 < (st.s.tasks.getD ti default).line.length)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (carried : Handoff) (ended : Notice)
    (worked : StepRecord) : Keeps Q (moveOn st ti carried ended worked) := by sorry

/-! ## The review entered again and the rerun of the done attesters -/

/-- `reenterReview` only adds effects. -/
theorem grows_reenterReview (st : Stepping) (ti : Nat) : Grows st (reenterReview st ti) := by sorry

/-- `reenterReview` keeps the invariant: the task at `ti`, running at a review step, is put waiting for nothing (its
start exempt) and entered at its place (`enter_keeps`). Its exemptions leave the list. -/
theorem reenterReview_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hstep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hph : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.phase = Reviewing)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) :
    Keeps Q (reenterReview st ti) := by sorry

/-- The rerun of the done attesters only adds effects: each of its steps is a rejoin. -/
theorem grows_rerunDone (st : Stepping) : Grows st (rerunDone st) := by sorry

/-- The rerun of the done attesters keeps the invariant: each of its steps is a rejoin (`rejoinAttester_keeps`). -/
theorem rerunDone_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) : Keeps P (rerunDone st) := by sorry

/-! ## Exemptions of an id no task has -/

/-- Exemptions of ids no task of the state has may leave the list. -/
theorem Keeps.drop {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st)
    (hd : ∀ x ∈ P, x ∈ Q ∨ ∀ u ∈ st.s.tasks, u.id ≠ x.1) : Keeps Q st := by sorry

/-! ## `oweFailedFrom` and `setAgentWaitFailure` -/

theorem oweFailedFrom_ids (effects : List Effect) (from_ : Nat) (id : String) (why : FailedInput) :
    (oweFailedFrom effects from_ id why).map (·.id) = effects.map (·.id) := by sorry

/-- Marking an owed start failed keeps every field the invariant reads and the effects' ids. -/
theorem fr_oweFailed (st : Stepping) (from_ : Nat) (id : String) (why : FailedInput) :
    Fr st { st with effects := oweFailedFrom st.effects from_ id why } := by sorry

/-- A loop that may leave early, read at its place in the list (`C5Starts.forIn_pos_early`). -/
theorem forIn_early {α β : Type} [Inhabited α] (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : Nat → β → Prop) (Q : β → Prop) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      (∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b') ∨
      (∃ b', f (l.getD n default) b = pure (ForInStep.done b') ∧ Q b')) :
    Q (forIn l init f).run ∨ P l.length (forIn l init f).run := by sorry

/-- `setAgentWaitFailure` writes, in place, the first held start of the episode it names
(`C5Starts.setAgentWaitFailure_spec`). -/
theorem failure_spec (st : Stepping) (episode : Core.EffectID) (failed : FailedInput) :
    setAgentWaitFailure st episode failed = st ∨
      ∃ j w, st.s.agentWaiters[j]? = some w ∧ w.episode = episode ∧
        setAgentWaitFailure st episode failed =
          { st with s.agentWaiters := st.s.agentWaiters.set j { w with start.failed := failed } } := by sorry

theorem invalidAgentWait_failed (s : State) (w : AgentWaiter) (f : FailedInput) :
    invalidAgentWait s { w with start.failed := f } = invalidAgentWait s w := by sorry

/-- `setAgentWaitFailure` keeps the invariant: it writes only a held start's failed input, which no part of the
invariant reads (`invalidAgentWait` reads no `start.failed`). -/
theorem setAgentWaitFailure_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st)
    (ep : Core.EffectID) (f : FailedInput) : Keeps P (setAgentWaitFailure st ep f) := by sorry

theorem grows_setAgentWaitFailure (st : Stepping) (ep : Core.EffectID) (f : FailedInput) :
    Grows st (setAgentWaitFailure st ep f) := by sorry

/-- The return's search for the start it owed (`markAgentWait`) keeps the invariant. -/
theorem markAgentWait_keeps {P : List (String × Int64)} {q : Stepping} (h : Keeps P q) (from_ : Nat) (id : String)
    (why : FailedInput) : Keeps P (markAgentWait q from_ id why) := by sorry

theorem grows_markAgentWait (q : Stepping) (from_ : Nat) (id : String) (why : FailedInput) :
    Grows q (markAgentWait q from_ id why) := by sorry

/-! ## `returnInput` -/

/-- `inputTail`: the input written, entered moved back, its owed start marked failed, then the search for its held
start. -/
theorem inputTail_loop (st : Stepping) (id : String) (input : Task) (why : FailedInput) (carried : Handoff) :
    Rows.inputTail st id input why carried =
      markAgentWait
        { (enter { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks id).1 input } input true carried ""
            default) with
          effects := oweFailedFrom (enter { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks id).1 input }
            input true carried "" default).effects st.effects.length id why }
        st.effects.length id why := by sorry

theorem grows_inputTail (st : Stepping) (id : String) (input : Task) (why : FailedInput) (carried : Handoff) :
    Grows st (Rows.inputTail st id input why carried) := by sorry

/-- `returnInput` only adds effects. -/
theorem grows_returnInput (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff) :
    Grows st (returnInput st id place why carried) := by sorry

/-- `inputTail` keeps the invariant: the input, written running at a step waiting for nothing and exempt, is entered
(`enter_keeps`); the failure marks keep every field the invariant reads. -/
theorem inputTail_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) (id : String) (input : Task)
    (why : FailedInput) (carried : Handoff) {k : Nat} (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : input.id = (st.s.tasks.getD k default).id)
    (hl : input.line = (st.s.tasks.getD k default).line) (hn : input.needs = (st.s.tasks.getD k default).needs)
    (hheld : input.agentHeldByChildren = (st.s.tasks.getD k default).agentHeldByChildren)
    (hrun : input.state = TaskRunning) (hw : input.wait = "") (hstep : (stepAt input input.«at»).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ input.id → x ∈ Q) : Keeps Q (Rows.inputTail st id input why carried) := by sorry

/-- `returnInput` keeps the invariant: the input of `id`, at the index `taskIndex` finds, is put running at `place`, a
step of its line, waiting for nothing, and entered moved back; its exemptions leave the list. Where no task has the id
(`taskIndex` then answers index 0), the task there is the one returned, and the exemptions of the absent id stand for
no task. -/
theorem returnInput_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) (id : String)
    (place : Int64) (why : FailedInput) (carried : Handoff)
    (hi : (taskIndex st.s.tasks id).1 < st.s.tasks.length)
    (hplace : (stepAt (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ id → x ∈ Q) : Keeps Q (returnInput st id place why carried) := by sorry

/-! ## `returnInputs` -/

/-- `returnInputs` only adds effects. -/
theorem grows_returnInputs (st : Stepping) (ids : List String) (base : FailedInput) (carried : Handoff) :
    Grows st (returnInputs st ids base carried) := by sorry

/-- `returnInputs` keeps the invariant: each input it returns has an implementation step at its last implementing
place (`lastImplementation_spec`), so `returnInput_keeps` applies; exemptions stay. -/
theorem returnInputs_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (ids : List String)
    (base : FailedInput) (carried : Handoff) : Keeps P (returnInputs st ids base carried) := by sorry

/-! ## `returnAttested` -/

/-- `returnAttested` only adds effects. -/
theorem grows_returnAttested (st : Stepping) (ti : Nat) (c : Handoff) : Grows st (returnAttested st ti c).2 := by sorry

/-- Where `returnAttested` returns failed inputs, the task waits for its attestation (running at its step on a plan
that attests, implementing nothing, so carried) and its exemptions leave the list; the tells keep every field the
invariant reads; each returned input is entered (`returnInputs_keeps`). -/
theorem returnAttested_true_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hstep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (c : Handoff) :
    (returnAttested st ti c).1 = true → Keeps Q (returnAttested st ti c).2 := by sorry

/-- `returnAttested` keeps the invariant: where it returns nothing the stepping stands; where it returns the failed
inputs, the task waits for its attestation, carried, so its exemptions leave the list. -/
theorem returnAttested_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hstep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (c : Handoff) :
    Keeps P (returnAttested st ti c).2 ∧ ((returnAttested st ti c).1 = true → Keeps Q (returnAttested st ti c).2) := by sorry

/-! ## `returnWork` -/

theorem firstImpl_step (t : Task) :
    ∀ (l : List LineStep) (p q : Int64), Rows.firstImpl t l p = some q → isStepPlace t q = true
  := by sorry

theorem isStepPlace_step {t : Task} {p : Int64} (h : isStepPlace t p = true) : (stepAt t p).2 = true := by sorry

/-- `returnTarget`, where it names a place, names a step of the line. -/
theorem returnTarget_step {t : Task} (h : returnTarget t ≠ 0) : (stepAt t (returnTarget t)).2 = true := by sorry

theorem returnWork_zero {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String} {n : Notice}
    {w : StepRecord} (h : returnAttested st ti c = (false, st)) (h0 : targetOf (st.s.tasks.getD ti default) rt = 0) :
    returnWork st ti rt c reason n w = st := by sorry

/-- `returnWork` only adds effects. -/
theorem grows_returnWork (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) : Grows st (returnWork st ti returnTo carried reason ended worked) := by sorry

/-- `returnWork` keeps the invariant: where `returnAttested` returns failed inputs the task waits for its attestation
(carried); else the task is put running at its return place, a step of its line, waiting for nothing, and entered
moved back (`enter_keeps`). Its exemptions leave the list. -/
theorem returnWork_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length)
    (hT : (st.s.tasks.getD ti default).state = TaskRunning ∧
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    {returnTo : Int64} (hto : 0 < returnTo → (stepAt (st.s.tasks.getD ti default) returnTo).2 = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ (st.s.tasks.getD ti default).id → x ∈ Q) (carried : Handoff) (reason : String)
    (ended : Notice) (worked : StepRecord) : Keeps Q (returnWork st ti returnTo carried reason ended worked) := by sorry

/-! ## The axioms check -/


end Workflow.ProgressEntry

end ProgressLine
