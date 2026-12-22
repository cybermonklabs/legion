import Cores.ProgressLine.Workflow.GateRules
import Cores.ProgressLine.Workflow.Proofs
import Cores.ProgressLine.Workflow.CoverSpec

namespace ProgressLine
open _root_.Workflow

/-!
# The settle of the attestations, read from doc.go: `settle_moves`

doc.go lines 651-660: where Attests and the tree does not linger, each task whose attestation is complete is made done
(`AttestationComplete`, the gate's words of lines 565-569); then each task whose join is ready is settled: one that
implements nothing goes back to its first attesting place (`RejoinsIdle`, `RejoinsWaiting`, `Rejoined`, `AsksJoin`;
among the waiting, `RejoinsUnjoined`, a wait for attestation before its first join, LEGION 2026-12-19 11:30:16Z:
`unjoined_rejoins`),
and any other that waits for attestation at a step whose work stands moves on (`MovesOn`, `EndsStep`). `AttestRule`
states the three for one task. `settle_moves_frame` of ProofsSettle.lean is the frame, what the settle may move;
`settle_moves` here is the rule, that frame and `AttestRule` for each task.

The copy's loop reads each task's join in the task list `finishAttested` left, and its row in the rows the moves
before it left. Both read what the input holds: the join readers read only ids, needs, lines, heads and whether steps
passed (`view`), which making a task done keeps, and a move writes rows of the task it moves only (`rowsOf_moveOn`).
-/

namespace Workflow

namespace SettleAttest

open SettleFrame

set_option linter.unusedSimpArgs false

/-! ## What the join readers read of a task -/

theorem view_eq {u v : Task} (h : view u = view v) :
    u.id = v.id ∧ u.needs = v.needs ∧ u.line = v.line ∧ u.passedHead = v.passedHead ∧
      u.joinedHead = v.joinedHead ∧ stepsPassed u = stepsPassed v ∧ u.endedUnmerged = v.endedUnmerged := by sorry

theorem carriedUnmerged_view {u v : Task} (h : view u = view v) : carriedUnmerged u = carriedUnmerged v := by sorry

theorem ids_of_view {a b : List Task} (h : a.map view = b.map view) : a.map (·.id) = b.map (·.id) := by sorry

theorem getD_view {a b : List Task} (h : a.map view = b.map view) (i : Nat) :
    view (a.getD i default) = view (b.getD i default) := by sorry

theorem taskIndex_ids {a b : List Task} (h : a.map (·.id) = b.map (·.id)) (id : String) :
    taskIndex a id = taskIndex b id := by sorry

theorem taskOf_view {a b : List Task} (h : a.map view = b.map view) (id : String) :
    (taskOf a id).2 = (taskOf b id).2 ∧ view (taskOf a id).1 = view (taskOf b id).1 := by sorry

theorem visitInputs_view {a b : List Task} (h : a.map view = b.map view) :
    ∀ (fuel : Nat) (id : String) (acc : List String × List String),
      visitInputs a fuel id acc = visitInputs b fuel id acc
  := by sorry

theorem forIn_congr_ids {β : Type} {a b : List Task} (h : a.map (·.id) = b.map (·.id)) (init : β)
    (f : Task → β → Id (ForInStep β)) (hf : ∀ u v r, u.id = v.id → f u r = f v r) :
    forIn a init f = forIn b init f := by sorry

theorem implementationInputs_view {a b : List Task} (h : a.map view = b.map view) (t : Task) :
    implementationInputs a t = implementationInputs b t := by sorry

/-- Tasks the join readers read alike give a join the same ids. -/
theorem joinIds_view {a b : List Task} (h : a.map view = b.map view) (t : Task) :
    joinIds a t = joinIds b t := by sorry

theorem joinInputs_view {a b : List Task} (h : a.map view = b.map view) (t : Task) :
    joinInputs a t = joinInputs b t := by sorry

theorem joinedCurrent_view {a b : List Task} (h : a.map view = b.map view) (t : Task) :
    joinedCurrent a t = joinedCurrent b t := by sorry

/-! ## A task whose attestation is complete -/

theorem view_finished (s : State) (T : Task) : view (finished s T) = view T := by sorry

theorem incomplete_iff (s : State) (t : Task) :
    (!inputsDone s.tasks t || !joinedCurrent s.tasks t || !taskAttested s t.id || !attesterCovered s t ||
      !containsAttestationHeads s t || !passedHeadCurrent s t) = true ↔ ¬ AttestationComplete s t := by sorry

theorem rows_tellInputHead (st : Stepping) (input source verdict head : String) :
    (tellInputHead st input source verdict head).s.rows = st.s.rows := by sorry

theorem rows_queue (st : Stepping) (s : State) (T : Task) : (queueAttestationRead st s T).s.rows = st.s.rows := by sorry

/-- `finishPass` makes done, in the round's state, each passed task whose attestation is complete, and keeps the
rows. -/
theorem finishPass_tasks (st : Stepping) :
    (finishPass st).s.tasks = st.s.tasks.map (finished st.s) ∧ (finishPass st).s.rows = st.s.rows := by sorry

/-! ## One round of the copy is `roundWritten` -/

theorem tells_inner (t : Task) : ∀ (evs : List Attestation) (st : Stepping),
    (forIn (m := Id) evs st fun a r =>
      if (a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass) = true then
        pure (ForInStep.yield (tellInputHead r t.id t.passedHead "passed" a.readHead))
      else pure (ForInStep.yield r)) =
    evs.foldl (fun st a =>
      if (a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass) = true then
        tellInputHead st t.id t.passedHead "passed" a.readHead
      else st) st
  := by sorry

theorem tells_outer (evs : List Attestation) : ∀ (L : List Task) (st : Stepping),
    (forIn (m := Id) L st fun t r =>
      if (!implements t || !stepsPassed t) = true then pure (ForInStep.yield r)
      else do
        let r ← forIn evs r fun a r =>
          if (a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass) = true then
            pure (ForInStep.yield (tellInputHead r t.id t.passedHead "passed" a.readHead))
          else pure (ForInStep.yield r)
        pure (ForInStep.yield r)) =
    L.foldl (fun st t =>
      if (!implements t || !stepsPassed t) = true then st
      else evs.foldl (fun st a =>
        if (a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass) = true then
          tellInputHead st t.id t.passedHead "passed" a.readHead
        else st) st) st
  := by sorry

theorem queue_with_tasks (R : Stepping) (s : State) (t : Task) (ts : List Task) :
    queueAttestationRead { R with s.tasks := ts } s t = { queueAttestationRead R s t with s.tasks := ts } := by sorry

theorem reads_with_tasks (s : State) : ∀ (L : List Task) (R : Stepping) (ts : List Task),
    L.foldl (fun st t => if (t.state != TaskPassed) = true then st else queueAttestationRead st s t)
      { R with s.tasks := ts } =
    { L.foldl (fun st t => if (t.state != TaskPassed) = true then st else queueAttestationRead st s t) R with
      s.tasks := ts }
  := by sorry

theorem reads_loop (s : State) : ∀ (L : List Task) (st : Stepping) (i : Nat),
    ∃ ts, (forIn (m := Id) L (st, i) fun t r =>
      if (t.state != TaskPassed) = true then pure (ForInStep.yield (r.fst, r.snd + 1))
      else
        if (!inputsDone s.tasks t || !joinedCurrent s.tasks t || !taskAttested s t.id || !attesterCovered s t ||
            !containsAttestationHeads s t || !passedHeadCurrent s t) = true then
          pure (ForInStep.yield (queueAttestationRead r.fst s t, r.snd + 1))
        else
          pure (ForInStep.yield ({ queueAttestationRead r.fst s t with
            s.tasks := putTask (queueAttestationRead r.fst s t).s.tasks r.snd
              { (queueAttestationRead r.fst s t).s.tasks.getD r.snd default with state := TaskDone, wait := "" } },
            r.snd + 1))).fst =
      { L.foldl (fun st t => if (t.state != TaskPassed) = true then st else queueAttestationRead st s t) st with
        s.tasks := ts }
  := by sorry

/-- doc.go:662-663, one pass of the copy's finish is one round whole: its tells, its reads, and each task whose
attestation is complete made done (`roundWritten`). -/
theorem finishPass_eq (X : Stepping) : finishPass X = roundWritten X := by sorry

theorem finishRounds_inv (I : Stepping → Prop) (hI : ∀ x, I x → I (finishPass x)) :
    ∀ (fuel : Nat) (x : Stepping), I x → I (finishRounds fuel x)
  := by sorry

theorem getD_map_task (l : List Task) (f : Task → Task) {j : Nat} (hj : j < l.length) :
    (l.map f).getD j default = f (l.getD j default) := by sorry

theorem map_view_finished (s : State) (l : List Task) : (l.map (finished s)).map view = l.map view := by sorry

theorem finishAttested_rows_view (st : Stepping) :
    (finishAttested st).s.rows = st.s.rows ∧ (finishAttested st).s.tasks.map view = st.s.tasks.map view := by sorry

/-- A passed task whose attestation is complete is made done. -/
theorem finishAttested_done (st : Stepping) {j : Nat} (hj : j < st.s.tasks.length)
    (hp : (st.s.tasks.getD j default).state = TaskPassed)
    (hc : AttestationComplete st.s (st.s.tasks.getD j default)) :
    (finishAttested st).s.tasks.getD j default =
      { st.s.tasks.getD j default with state := TaskDone, wait := "" } := by sorry

/-- A passed task whose join is not current is never made done. -/
theorem finishAttested_keeps (st : Stepping) {j : Nat} (hj : j < st.s.tasks.length)
    (hcur : joinedCurrent st.s.tasks (st.s.tasks.getD j default) = false) :
    (finishAttested st).s.tasks.getD j default = st.s.tasks.getD j default := by sorry

/-! ## The rows of another task -/

theorem rowOf_filter (id : String) (p : Int64) (r : String) : ∀ rows : List Row,
    rowOf rows id p r = rowOf (rows.filter (·.task == id)) id p r
  := by sorry

theorem filter_set_of_false {α : Type} (p : α → Bool) {v : α} (hv : p v = false) :
    ∀ (l : List α) (i : Nat), (∀ h : i < l.length, p l[i] = false) → (l.set i v).filter p = l.filter p
  := by sorry

theorem filter_putRow_ne {rows : List Row} {row : Row} {id : String} (h : row.task ≠ id) :
    (putRow rows row).filter (·.task == id) = rows.filter (·.task == id) := by sorry

theorem rowOf_putRow_ne {rows : List Row} {row : Row} {id : String} (h : row.task ≠ id) (p : Int64) (r : String) :
    rowOf (putRow rows row) id p r = rowOf rows id p r := by sorry

theorem enteredRow_task (s : State) (t : Task) (step : LineStep) : (enteredRow s t step).1.task = t.id := by sorry

theorem RowsOf.refl (id : String) (a : Stepping) : RowsOf id a a := by sorry

theorem RowsOf.trans {id : String} {a b c : Stepping} (h1 : RowsOf id a b) (h2 : RowsOf id b c) : RowsOf id a c := by sorry

theorem RowsOf.of_eq {id : String} {a b : Stepping} (h : b.s.rows = a.s.rows) : RowsOf id a b := by sorry

theorem RowsOf.put {id : String} {a b : Stepping} {row : Row} (h : b.s.rows = putRow a.s.rows row)
    (hne : row.task ≠ id) : RowsOf id a b := by sorry

theorem mergeAttested_rows (st : Stepping) (ti : Nat) : (mergeAttested st ti).2.s.rows = st.s.rows := by sorry

theorem waitAttestation_rows (st : Stepping) (j : Nat) : (waitAttestation st j).s.rows = st.s.rows := by sorry

theorem passAttested_rows (st : Stepping) (j : Nat) : (passAttested st j).2.s.rows = st.s.rows := by sorry

theorem passRecorded_line (st : Stepping) (ti : Nat) :
    (passRecorded st ti).1.line = (st.s.tasks.getD ti default).line := by sorry

theorem passRecorded_at (st : Stepping) (ti : Nat) :
    (passRecorded st ti).1.«at» = (st.s.tasks.getD ti default).«at» := by sorry

/-- A move held at the merge's gate is a move where the gate is read. -/
theorem passAttested_held_gate (st : Stepping) (j : Nat) (h : (passAttested st j).1 = true) :
    GateRead (st.s.tasks.getD j default) := by sorry

theorem by_prop {P Q R G : Prop} (h1 : P → Q) (h2 : ¬ P → R) (hq : Q → G) (hr : R → G) : G := by sorry

theorem by_bool {b : Bool} {Q R G : Prop} (h1 : b = true → Q) (h2 : b = false → R) (hq : Q → G) (hr : R → G) :
    G := by sorry

/-- An entry writes rows of the entered task only: none, or one row of its id put. -/
theorem entry_rows {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) :
    s'.rows = B.s.rows ∨ ∃ row : Row, row.task = T'.id ∧ s'.rows = putRow B.s.rows row := by sorry

/-- An entry at a step that is no hold point, no acceptance and no merge leaves the entered task at its place, waiting
as it did or for its agent, in its state or waiting for its children. -/
theorem entry_review {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) (hi : i < B.s.tasks.length) (hhp : ¬ HoldPoint T')
    (hacc : (stepAt T' T'.«at»).1.phase ≠ Accepting) (hmer : (stepAt T' T'.«at»).1.phase ≠ Merging) :
    (s'.tasks.getD i default).«at» = T'.«at» ∧
      ((s'.tasks.getD i default).wait = T'.wait ∨ (s'.tasks.getD i default).wait = WaitAgent) ∧
      ((s'.tasks.getD i default).state = T'.state ∨ (s'.tasks.getD i default).state = TaskAwaitingChildren) := by sorry

/-- A task standing at a review is at no hold point. -/
theorem noHold_review {t : Task} (hp : (stepAt t t.«at»).1.phase = Reviewing) : ¬ HoldPoint t := by sorry

theorem rows_forget (st : Stepping) (task : String) : (forgetRunningAgent st task).s.rows = st.s.rows := by sorry

theorem rows_tellEnded (st : Stepping) (n : Notice) : (tellEnded st n).s.rows = st.s.rows := by sorry

theorem rows_mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.rows = st.s.rows := by sorry

theorem rows_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.rows = st.s.rows := by sorry

/-- A move on of task `j` keeps every other task's rows. -/
theorem rowsOf_moveOn (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) {id : String}
    (hid : (st.s.tasks.getD j default).id ≠ id) : RowsOf id st (moveOn st j c n w) := by sorry

theorem rows_rejoin (st : Stepping) (j : Nat) : (rejoinAttester st j).s.rows = st.s.rows := by sorry

theorem rowAt_of {a b : List Row} {id : String} (h : ∀ p r, rowOf b id p r = rowOf a id p r) (p : Int64)
    (r : String) : rowAt b id p r = rowAt a id p r := by sorry

theorem endingOf_fields (s : State) (t : Task) (p : Phase) (row : Row) (entry : Run) :
    (endingOf s t p row entry).2.task = t.id ∧ (endingOf s t p row entry).2.place = t.«at» ∧
      (endingOf s t p row entry).2.role = (stepAt t t.«at»).1.role ∧ (endingOf s t p row entry).2.claim = row.claim ∧
      (endingOf s t p row entry).2.record = row.record := by sorry

theorem endingOf_result (s : State) (t : Task) (p : Phase) (row : Row) (entry : Run) :
    (endingOf s t p row entry).2.result = "" := by sorry

/-- The run a settle's move on ends is passed: `endingOf` names no result. -/
theorem workedEnd_ending (s : State) (t : Task) (p : Phase) (row : Row) (entry : Run) :
    workedEnd (endingOf s t p row entry).2 = { (endingOf s t p row entry).2 with result := ResultPassed } := by sorry

/-- A move on of a task waiting for its attestation is held at the merge's gate, still waiting, or ends its step. -/
theorem moveOn_ends (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < st.s.tasks.length) (hw : (st.s.tasks.getD j default).wait = WaitAttestation) :
    ((passAttested st j).1 = true ∧
      ((moveOn st j c n w).s.tasks.getD j default).wait = WaitAttestation ∧ GateRead (st.s.tasks.getD j default) ∧
      ((st.s.tasks.getD j default).state ≠ TaskPassed →
        ((moveOn st j c n w).s.tasks.getD j default).state ≠ TaskPassed)) ∨
    (passAttested st j).1 = false ∧ ∃ l, (moveOn st j c n w).effects = st.effects ++ l ∧
      ∃ f ∈ l, f.kind = EffectEndStep ∧ f.step = workedEnd w := by sorry

theorem passRecorded_waiting (st : Stepping) (ti : Nat)
    (hw : (st.s.tasks.getD ti default).wait = WaitAttestation) :
    passRecorded st ti = (st.s.tasks.getD ti default, true) := by sorry

theorem gateRead_bool (st : Stepping) (t : Task) (ha : st.s.attests = true) :
    (st.s.attests && merges t && lastStepOf t && decide (t.«at» < Int64.ofNat t.line.length)) = true ↔ GateRead t := by sorry

theorem put_self (x : Stepping) (j : Nat) :
    ({ x with s.tasks := putTask x.s.tasks j (x.s.tasks.getD j default) } : Stepping) = x := by sorry

/-- A pass of a task waiting for its attestation: held where the gate is read and shut; else its wait left, the task
otherwise as it was. -/
theorem passAttested_waiting (x : Stepping) (j : Nat) (hj : j < x.s.tasks.length) (ha : x.s.attests = true)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation)
    (hs : (x.s.tasks.getD j default).state ≠ TaskPassed) :
    ((passAttested x j).1 = true ↔ GateRead (x.s.tasks.getD j default) ∧ ¬ GateOpensAt x j) ∧
    ((passAttested x j).1 = false →
      (passAttested x j).2.s.tasks.getD j default = { x.s.tasks.getD j default with wait := "" }) := by sorry

/-- doc.go lines 551-561, a move on from the stepping `B` of the task at index `i`, its wait left, carrying `c`, telling
`ended`, its run `w` ended as `workedEnd` says (passed unless `w` names a result), on the plan of the settle's input
state `s`. Past the last place the task is done, or passed where `s` attests and its line holds no merge (doc.go
558-559, `doneState`); it leaves the running agents (`leftAgents`, doc.go:114-118); `ended` is told and the run's end
emitted, numbered one after another from `B`'s last effect id (doc.go:16-18); nothing else changes (`EntryOutput`).
Else it stands at the next place, which is entered (`Entry`). -/
def MovesFrom (s : State) (B : Stepping) (i : Nat) (c : Handoff) (ended : Notice) (w : StepRecord) (s' : State)
    (effs : List Effect) : Prop :=
  let T := B.s.tasks.getD i default
  let tail := [endStepOf (workedEnd w)]
  (T.«at» + 1 > Int64.ofNat T.line.length →
    EntryOutput { B.s with tasks := B.s.tasks.set i { T with state := doneState s T } }
      (afterTold ended B.s.lastEffect) (leftAgents B.s T.id) (B.effects ++ toldAt ended (B.s.lastEffect + 1)) tail
      s' effs) ∧
  (¬ T.«at» + 1 > Int64.ofNat T.line.length →
    Entry B i { T with «at» := T.«at» + 1 } false c "" ended tail s' effs)

theorem movesFrom_congr {s : State} {B : Stepping} {k : Nat} {c : Handoff} {e : Notice} {w : StepRecord}
    {s1 s2 : State} {e1 e2 : List Effect} (h : MovesFrom s B k c e w s1 e1) (hs : s1 = s2) (he : e1 = e2) :
    MovesFrom s B k c e w s2 e2 := by sorry

/-- A move on the gate lets through is a `MovesFrom` of the stepping the pass leaves, on a plan that attests as that
stepping does. -/
theorem moveOn_moves (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord) {s : State}
    (hsB : (passAttested x j).2.s.attests = s.attests) (hj : j < x.s.tasks.length)
    (hN : (x.s.tasks.map (·.id)).Nodup) (h : (passAttested x j).1 = false) :
    MovesFrom s (passAttested x j).2 j c n w (moveOn x j c n w).s (moveOn x j c n w).effects := by sorry

/-! ## The rounds that make tasks done -/

theorem growAttested_told (s : State) (T : List Told) :
    ∀ (fuel : Nat) (r : List String), growAttested { s with told := T } fuel r = growAttested s fuel r
  := by sorry

theorem complete_told (s : State) (T : List Told) (t : Task) :
    AttestationComplete { s with told := T } t ↔ AttestationComplete s t := by sorry

theorem complete_upd (s : State) (ts : List Task) (T : List Told) (L : Core.EffectID) (t : Task) :
    AttestationComplete { s with tasks := ts, told := T, lastEffect := L } t ↔
      AttestationComplete { s with tasks := ts } t := by sorry

theorem finished_rest {s a : State} (h : Rest s a) : finished a = finished { s with tasks := a.tasks } := by sorry

theorem Keeps3.refl (a : State) : Keeps3 a a := by sorry

theorem Keeps3.trans {a b c : State} (h1 : Keeps3 a b) (h2 : Keeps3 b c) : Keeps3 a c := by sorry

theorem Keeps3.rest {s a : State} (h : Keeps3 s a) : Rest s a := by sorry

theorem keeps3_tellInputHead (st : Stepping) (input source verdict head : String) :
    Keeps3 st.s (tellInputHead st input source verdict head).s := by sorry

theorem keeps3_queue (x : Stepping) (s : State) (T : Task) : Keeps3 x.s (queueAttestationRead x s T).s := by sorry

theorem keeps3_finishPass (X : Stepping) : Keeps3 X.s (finishPass X).s := by sorry

theorem doneTasks_eq (ts : List Task) : doneTasks ts = doneCount ts := by sorry

theorem finishRounds_tasks (s : State) :
    ∀ (fuel : Nat) (X : Stepping), Keeps3 s X.s → (finishRounds fuel X).s.tasks = roundsOf s fuel X.s.tasks
  := by sorry

/-- The copy's finish makes done exactly the tasks the rounds of doc.go lines 651-652 make done. -/
theorem finishAttested_tasks (st : Stepping) : (finishAttested st).s.tasks = finishedTasks st.s := by sorry

/-- The copy's rounds are the rounds `roundsWritten` repeats, fuel for fuel: the same stop test, each round whole. -/
theorem finishRounds_eq : ∀ (fuel : Nat) (X : Stepping), finishRounds fuel X = roundsWritten fuel X
  := by sorry

/-- doc.go:651-652 and 662-663: the copy's finish is the rounds whole (`RoundsWrite`). -/
theorem finishAttested_eq (X : Stepping) : finishAttested X = roundsWritten (X.s.tasks.length + 1) X := by sorry

theorem roundsOf_keeps {s a : State} (h : Keeps3 s a) : ∀ (n : Nat) (ts : List Task), roundsOf a n ts = roundsOf s n ts
  := by sorry

/-! ## What the rounds and the reads write -/

theorem Keeps4.trans {a b c : State} (h1 : Keeps4 a b) (h2 : Keeps4 b c) : Keeps4 a c := by sorry

theorem Keeps3.keeps4 {a b : State} (h : Keeps3 a b) : Keeps4 a b := by sorry

theorem RoundsFrame.refl (X : Stepping) : RoundsFrame X X := by sorry

theorem keeps4_issue {a b : State} (h : Keeps4 a b) : b.issue = a.issue := by sorry

theorem RoundsFrame.trans {X Y Z : Stepping} (h1 : RoundsFrame X Y) (h2 : RoundsFrame Y Z) : RoundsFrame X Z := by sorry

theorem roundsFrame_emit_read (x : Stepping) (e : Effect) (hk : e.kind = EffectReadInputs) :
    RoundsFrame x (emit x e).2 := by sorry

theorem roundsFrame_tasks (x : Stepping) (ts : List Task) : RoundsFrame x { x with s.tasks := ts } := by sorry

theorem roundsFrame_queue (x : Stepping) (s : State) (T : Task) : RoundsFrame x (queueAttestationRead x s T) := by sorry

theorem toldOrder_eq {x y : Told} (h : ((compare x.kind y.kind).then (compare x.key y.key)) = .eq) : x = y := by sorry

theorem mem_putTold_of_mem {l : List Told} {v x : Told} (hx : x ∈ l) : x ∈ putTold l v := by sorry

/-- One told message of an input's head, then its tell: what `tellInputHead` adds for one task. -/
theorem roundsFrame_tell_emit {x p : Stepping} (hp : RoundsFrame x p) (told : Told) (hk : told.kind = ToldInputHead)
    (hc : told ∉ p.s.told) (e : Effect) (hek : e.kind = EffectTell)
    (hw : ∃ input source head, e.tell.why = inputHeadWords input p.s.issue "passed" head source e.tell.task) :
    RoundsFrame x (emit { p with s.told := putTold p.s.told told } e).2 := by sorry

theorem not_mem_of_contains {l : List Told} {a : Told} (h : l.contains a = false) : a ∉ l := by sorry

theorem roundsFrame_tellInputHead (x : Stepping) (input source head : String) :
    RoundsFrame x (tellInputHead x input source "passed" head) := by sorry

theorem roundsFrame_finishPass (X : Stepping) : RoundsFrame X (finishPass X) := by sorry

theorem roundsFrame_finishAttested (X : Stepping) : RoundsFrame X (finishAttested X) := by sorry

/-- The rounds whole write within their frame. -/
theorem roundsFrame_of_write {X Y : Stepping} (h : RoundsWrite X Y) : RoundsFrame X Y := by sorry

/-- The copy's finish writes the rounds whole. -/
theorem roundsWrite_finishAttested (X : Stepping) : RoundsWrite X (finishAttested X) := by sorry

theorem roundsFrame_mergeAttested (x : Stepping) (j : Nat) :
    RoundsFrame x (mergeAttested x j).2 ∧ (mergeAttested x j).2.s.tasks = finishedTasks x.s := by sorry

/-- The tasks the attestation wait leaves: the task at `j` waiting. It also withdraws the starts still owed at its place
(`waitAttestation_withdraws`), so it is not a frame of the rounds. -/
theorem waitAttestation_setTasks (M : Stepping) (j : Nat) :
    (waitAttestation M j).s.tasks = M.s.tasks.set j { M.s.tasks.getD j default with wait := WaitAttestation } := by sorry

theorem waitAttestation_attests (M : Stepping) (j : Nat) : (waitAttestation M j).s.attests = M.s.attests := by sorry

/-- doc.go:569-574, the copy's gate read is `gateRead`: the rounds whole, then the ancestry read, whatever the other
tasks (`mergeAttested_reads`). -/
theorem mergeAttested_gateRead (x : Stepping) (j : Nat) : (mergeAttested x j).2 = gateRead x j := by sorry

theorem passAttested_held_eq (x : Stepping) (j : Nat) (hw : (x.s.tasks.getD j default).wait = WaitAttestation)
    (hb : (passAttested x j).1 = true) : (passAttested x j).2 = waitAttestation (mergeAttested x j).2 j := by sorry

/-- The copy's held pass of a task that waits for attestation is the `HeldMove`. -/
theorem held_writes (x : Stepping) (j : Nat) (hw : (x.s.tasks.getD j default).wait = WaitAttestation)
    (hb : (passAttested x j).1 = true) : HeldMove x j (passAttested x j).2 := by sorry

/-- The copy's pass of a task that waits for attestation, on an attesting plan, where the gate lets it through, is
`passedFrom`. -/
theorem passAttested_passedFrom (x : Stepping) (j : Nat) (ha : x.s.attests = true)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation) (hb : (passAttested x j).1 = false) :
    (passAttested x j).2 = passedFrom x j := by sorry

/-- The gate read writes within the rounds' frame, and leaves the tasks the rounds leave: it is the copy's gate read
(`mergeAttested_gateRead`), the rounds then at most one ancestry read. -/
theorem roundsFrame_gateRead (X : Stepping) (k : Nat) :
    RoundsFrame X (gateRead X k) ∧ (gateRead X k).s.tasks = finishedTasks X.s := by sorry

theorem keeps4_attests {a b : State} (h : Keeps4 a b) : b.attests = a.attests := by sorry

/-- The pass recorded keeps the time. -/
theorem passedFrom_at (X : Stepping) (k : Nat) : (passedFrom X k).«at» = X.«at» := by sorry

/-- The pass recorded keeps whether the plan attests. -/
theorem passedFrom_attests (X : Stepping) (k : Nat) : (passedFrom X k).s.attests = X.s.attests := by sorry

/-- A move on the gate lets through keeps the time of the pass it starts from. -/
theorem moveOn_at_through {x : Stepping} {j : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : (passAttested x j).1 = false) : (moveOn x j c n w).«at» = (passAttested x j).2.«at» := by sorry

/-- The gate read on a stepping `X` that is the input `st` but for its tasks, told messages and effect ids: the rounds
on `X`'s tasks, the rest `st`'s. -/
theorem gateOpensAt_iff {st X : Stepping} (h : Keeps3 st.s X.s) (k : Nat) :
    GateOpensAt X k ↔
      GateOpen { st.s with tasks := roundsOf st.s (X.s.tasks.length + 1) X.s.tasks }
        ((roundsOf st.s (X.s.tasks.length + 1) X.s.tasks).getD k default) := by sorry

/-! ## The stepping at a task's move -/

theorem settlePass_eq (st : Stepping) :
    settlePass st = if (!st.s.attests || st.s.lingers) = true then st
      else Id.run (forIn (finishAttested st).s.tasks (finishAttested st) (settleBody (finishAttested st).s)) := by sorry

theorem settleBody_yield (settled : State) (t : Task) (st : Stepping) :
    settleBody settled t st = ForInStep.yield (settleStep settled t st) := by sorry

theorem settleAt_succ (st : Stepping) {j : Nat} (hj : j < (finishAttested st).s.tasks.length) :
    settleAt st (j + 1) =
      settleStep (finishAttested st).s ((finishAttested st).s.tasks.getD j default) (settleAt st j) := by sorry

theorem rejoin_attests (st : Stepping) (j : Nat) : (rejoinAttester st j).s.attests = st.s.attests := by sorry

theorem finishAttested_attests (st : Stepping) : (finishAttested st).s.attests = st.s.attests := by sorry

theorem mergeAttested_attests (st : Stepping) (ti : Nat) : (mergeAttested st ti).2.s.attests = st.s.attests := by sorry

theorem passAttested_attests (st : Stepping) (j : Nat) : (passAttested st j).2.s.attests = st.s.attests := by sorry

theorem moveOn_attests (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord) :
    (moveOn st j c n w).s.attests = st.s.attests := by sorry

theorem reenter_attests (x : Stepping) (n : Nat) : (reenterReview x n).s.attests = x.s.attests := by sorry

theorem settleBody_attests (settled : State) (t : Task) (x : Stepping) :
    ∀ y, settleBody settled t x = ForInStep.yield y → y.s.attests = x.s.attests := by sorry

theorem settleStep_attests (settled : State) (t : Task) (x : Stepping) :
    (settleStep settled t x).s.attests = x.s.attests := by sorry

theorem settleAt_attests (st : Stepping) (j : Nat) : (settleAt st j).s.attests = st.s.attests := by sorry

/-! ## The rule -/

/-- doc.go lines 551-561 for the task `T` at index `k` of `st`, its move read on the stepping `X` its settle reached it
with: `T` is the task there, its pass is recorded (`passedFrom X k`: where the merge's gate is read, the gate read on
`X`; then `T`'s wait left; as `AttestFrame` keeps the rest), and from there `T` moves on on `st`'s plan (`MovesFrom`),
carrying its row's report, the phase-finished notice and its run as the step it left reads them; the settle's effects
`outEffs` go on from the move's, and its task `outT` is the moved task, or that task made done from passed. -/
def MovedOn (st : Stepping) (k : Nat) (outT : Task) (outEffs : List Effect) : Prop :=
  let X := settleAt st k
  let T := st.s.tasks.getD k default
  let step := (stepAt T T.«at»).1
  let ending := endingOf X.s T step.phase (stepRow st.s T) (entryRun X.s.runs T.id T.«at» step.role).1
  let B := passedFrom X k
  ∃ s' effs, X.s.tasks.getD k default = T ∧ AttestFrame X B ∧ B.s.tasks.getD k default = { T with wait := "" } ∧
    MovesFrom st.s B k (rowHandoff step.phase (stepRow st.s T)) ending.1 ending.2 s' effs ∧
    (∃ l, outEffs = effs ++ l) ∧ DoneOrSame (s'.tasks.getD k default) outT

/-- R13's stale-pass rerun of a review (LEGION's decision of 2026-12-18 08:34Z on #10082) for the task `T` at index
`k` of `st`, read on the stepping `X` its settle reached it with: `T` is the task there, and from `X` it enters its
review again, its wait ended, not moved back and carrying nothing (`Entry`, the `enter` of every move); the settle's
effects `outEffs` go on from the entry's, and its task `outT` is the entered task, or that task made done from
passed. -/
def ReenteredAt (st : Stepping) (k : Nat) (outT : Task) (outEffs : List Effect) : Prop :=
  let X := settleAt st k
  let T := st.s.tasks.getD k default
  ∃ s' effs, X.s.tasks.getD k default = T ∧ Entry X k { T with wait := "" } false default "" default [] s' effs ∧
    (∃ l, outEffs = effs ++ l) ∧ DoneOrSame (s'.tasks.getD k default) outT

/-- What the settle did by `x` to task `k` of `st` that goes back, moves on, or enters its review again. -/
def Good (st : Stepping) (k : Nat) (x : Stepping) : Prop :=
  ((RejoinsIdle st.s (st.s.tasks.getD k default) ∨ RejoinsWaiting st.s (st.s.tasks.getD k default)) →
    (stepAt (st.s.tasks.getD k default) (firstAttesting (st.s.tasks.getD k default))).2 = true →
    x.s.tasks.getD k default = Rejoined (st.s.tasks.getD k default) ∧
      ∃ l, x.effects = st.effects ++ l ∧ AsksJoin (st.s.tasks.getD k default) l) ∧
  (MovesOn st.s (st.s.tasks.getD k default) →
    ((¬ GateRead (st.s.tasks.getD k default) ∨ GateOpensAt (settleAt st k) k) →
      (∃ l, x.effects = st.effects ++ l ∧ EndsStep st.s (st.s.tasks.getD k default) l) ∧
      MovedOn st k (x.s.tasks.getD k default) x.effects) ∧
    (GateRead (st.s.tasks.getD k default) → ¬ GateOpensAt (settleAt st k) k →
      (x.s.tasks.getD k default).wait = WaitAttestation ∧ (x.s.tasks.getD k default).state ≠ TaskPassed)) ∧
  (ReentersReview st.s (st.s.tasks.getD k default) → ReenteredAt st k (x.s.tasks.getD k default) x.effects)

theorem running_ne_passed' : TaskRunning ≠ TaskPassed := by sorry

theorem MovedOn.frame {st : Stepping} {k : Nat} {xT yT : Task} {xe ye : List Effect} (h : MovedOn st k xT xe)
    (hd : DoneOrSame xT yT) (he : ∃ l, ye = xe ++ l) : MovedOn st k yT ye := by sorry

theorem ReenteredAt.frame {st : Stepping} {k : Nat} {xT yT : Task} {xe ye : List Effect} (h : ReenteredAt st k xT xe)
    (hd : DoneOrSame xT yT) (he : ∃ l, ye = xe ++ l) : ReenteredAt st k yT ye := by sorry

theorem Good.frame {st x y : Stepping} {k n : Nat} (h : Good st k x) (hF : Frame n x y) (hkn : k ≠ n) :
    Good st k y := by sorry

theorem rejoin_exact (x : Stepping) (n : Nat) (hn : n < x.s.tasks.length)
    (hi : implements (x.s.tasks.getD n default) = false)
    (hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true) :
    (rejoinAttester x n).s.tasks.getD n default = Rejoined (x.s.tasks.getD n default) ∧
    ∃ l, (rejoinAttester x n).effects = x.effects ++ l ∧ AsksJoin (x.s.tasks.getD n default) l := by sorry

/-- doc.go lines 654-656, the rejoin of the task at index `k` from the stepping `X`: each task owed for it mooted as
entry superseded; then it is back at its first attesting place, running, waiting for its join, its Pass and
JoinAttempt raised; then its join is asked at that place, from where it stood. -/
def rejoinedFrom (X : Stepping) (k : Nat) : Stepping :=
  let T := X.s.tasks.getD k default
  let owedT := X.s.owed.filter fun o => o.task == T.id
  let L := lastAfter X.s.lastEffect owedT
  let step := (stepAt T (firstAttesting T)).1
  { s := { X.s with
      tasks := X.s.tasks.set k (Rejoined T), owed := X.s.owed.filter (fun o => !(o.task == T.id)), lastEffect := L + 1 },
    effects := X.effects ++ emitted (mootOf X.s.issue Core.EntrySuperseded) X.s.lastEffect owedT ++
      [{ (default : Effect) with
          id := L + 1, kind := EffectJoin,
          join := { task := T.id, attempt := T.joinAttempt + 1, role := step.role, place := firstAttesting T,
                    phase := step.phase, «from» := standing T, reason := rejoinReason } }],
    «at» := X.«at» }

theorem rejoin_full (x : Stepping) (n : Nat) (hi : implements (x.s.tasks.getD n default) = false)
    (hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true) :
    rejoinAttester x n = rejoinedFrom x n := by sorry

theorem rejoin_noop (x : Stepping) (n : Nat)
    (hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = false) :
    rejoinAttester x n = x := by sorry

theorem moveOn_held (x : Stepping) (n : Nat) (c : Handoff) (e : Notice) (w : StepRecord)
    (hb : (passAttested x n).1 = true) (hw : (x.s.tasks.getD n default).wait = WaitAttestation) :
    moveOn x n c e w = (passAttested x n).2 := by sorry

/-- doc.go lines 551-569 for the task `T` at index `k` of the settle's input `st` that waits at a step whose work stands,
from the stepping `X` to `Y`: where the merge's gate is not read, or opens on `X`, its pass is recorded (`passedFrom X
k`: where the gate is read, the gate read on `X`; then `T`'s wait left) and it moves on from there on `st`'s plan
carrying its row's report, the step it left ended, at `X`'s time (`MovesFrom`); where the gate is read and shut on `X`,
the pass is held: the gate read on `X`, nothing else moves and nothing else is told, then `T` waits for attestation,
which withdraws the starts still owed at its place (LEGION, 2026-12-16 17:05Z; `HeldMove`). -/
def MovedStep (st : Stepping) (k : Nat) (X Y : Stepping) : Prop :=
  let T := st.s.tasks.getD k default
  let step := (stepAt T T.«at»).1
  let ending := endingOf X.s T step.phase (stepRow st.s T) (entryRun X.s.runs T.id T.«at» step.role).1
  let B := passedFrom X k
  ((¬ GateRead T ∨ GateOpensAt X k) →
    AttestFrame X B ∧ B.s.tasks.getD k default = { T with wait := "" } ∧ Y.«at» = X.«at» ∧
      MovesFrom st.s B k (rowHandoff step.phase (stepRow st.s T)) ending.1 ending.2 Y.s Y.effects) ∧
  (GateRead T → ¬ GateOpensAt X k →
    (∃ M, AttestFrame X M ∧ Y = waitAttestation M k) ∧ (Y.s.tasks.getD k default).wait = WaitAttestation ∧
      (Y.s.tasks.getD k default).state ≠ TaskPassed ∧ HeldMove X k Y)

/-- R13's stale-pass rerun of a review for the task `T` at index `k` of the settle's input `st`, from the stepping `X`
to `Y`: at `X`'s time, `T` enters its review again from `X`, its wait ended, not moved back and carrying nothing
(`Entry`). -/
def ReenteredStep (st : Stepping) (k : Nat) (X Y : Stepping) : Prop :=
  let T := st.s.tasks.getD k default
  Y.«at» = X.«at» ∧ Entry X k { T with wait := "" } false default "" default [] Y.s Y.effects

/-- doc.go lines 651-660, one task's settle, the task at index `k` of the settle's input `st`, from the stepping `X`
the settle reached it with to `Y`: a task that implements nothing and goes back by the rule rejoins (`rejoinedFrom`,
nothing where its line has no attesting place to go back to); a task that moves on by the rule moves (`MovedStep`); a
task waiting at a review whose approval is not of its pull request's head enters it again (`ReenteredStep`, R13's
stale-pass rerun, LEGION 2026-12-18 08:34Z); any other is left, `Y` is `X`. -/
def SettleStep (st : Stepping) (k : Nat) (X Y : Stepping) : Prop :=
  let T := st.s.tasks.getD k default
  ((RejoinsIdle st.s T ∨ RejoinsWaiting st.s T) →
    ((stepAt T (firstAttesting T)).2 = true → Y = rejoinedFrom X k) ∧
    ((stepAt T (firstAttesting T)).2 = false → Y = X)) ∧
  (MovesOn st.s T → MovedStep st k X Y) ∧
  (ReentersReview st.s T → ReenteredStep st k X Y) ∧
  (¬ (RejoinsIdle st.s T ∨ RejoinsWaiting st.s T) → ¬ MovesOn st.s T → ¬ ReentersReview st.s T → Y = X)

theorem idle_c1 {s : State} {T : Task} (h : RejoinsIdle s T) :
    (!implements T && (joinInputs s.tasks T).2 &&
      (T.state == TaskPassed || T.state == TaskRunning && T.wait == "" && !T.joinBlocked) &&
      (!joinedCurrent s.tasks T || T.state == TaskPassed && ownEvidenceStale s T) && T.«at» != 0) = true := by sorry

theorem waiting_c1 {s : State} {T : Task} (hr : T.state = TaskRunning) (hw : T.wait = WaitAttestation) :
    (!implements T && (joinInputs s.tasks T).2 &&
      (T.state == TaskPassed || T.state == TaskRunning && T.wait == "" && !T.joinBlocked) &&
      (!joinedCurrent s.tasks T || T.state == TaskPassed && ownEvidenceStale s T) && T.«at» != 0) = false := by sorry

theorem settled_guard {s : State} {T : Task} (h : WaitsSettled s T) :
    (T.state != TaskRunning || T.wait != WaitAttestation || !(joinInputs s.tasks T).2 || !(stepAt T T.«at»).2) =
      false := by sorry

theorem WaitsSettled.ready {s : State} {T : Task} (h : WaitsSettled s T) : WaitsReady s T := by sorry

theorem ready_guard {s : State} {T : Task} (h : WaitsReady s T) :
    (T.state != TaskRunning || T.wait != WaitAttestation || !(joinInputs s.tasks T).2 || !(stepAt T T.«at»).2) =
      false := by sorry

theorem stands_r1 {s : State} {T : Task} (h : WorkStandsDoc s T) :
    ((stepRow s T).completed == 0 &&
      ((stepRow s T).decision.state != DecisionApproved || (stepRow s T).decision.person)) = false := by sorry

/-- A step whose work does not stand is one the copy's guard reads as not standing. -/
theorem unstood_r1 {s : State} {T : Task} (h : ¬ WorkStandsDoc s T) :
    ((stepRow s T).completed == 0 &&
      ((stepRow s T).decision.state != DecisionApproved || (stepRow s T).decision.person)) = true := by sorry

theorem waiting_r2 {s : State} {T : Task} (h : RejoinsWaiting s T) :
    (!implements T &&
      (((stepRow s T).completed == 0 &&
          ((stepRow s T).decision.state != DecisionApproved || (stepRow s T).decision.person)) ||
        ((stepRow s T).verdict == VerdictFail || (stepRow s T).decision.state == DecisionChangesRequested) ||
        !joinedCurrent s.tasks T || ownEvidenceStale s T)) = true := by sorry

theorem moves_r2 {s : State} {T : Task} (h : MovesOn s T) :
    (!implements T &&
      (((stepRow s T).completed == 0 &&
          ((stepRow s T).decision.state != DecisionApproved || (stepRow s T).decision.person)) ||
        ((stepRow s T).verdict == VerdictFail || (stepRow s T).decision.state == DecisionChangesRequested) ||
        !joinedCurrent s.tasks T || ownEvidenceStale s T)) = false := by sorry

theorem moves_r3 {s : State} {T : Task} (h : MovesOn s T) :
    ((stepAt T T.«at»).1.phase == Reviewing && !onMain T &&
      !((stepRow s T).decision.state == DecisionApproved && (stepRow s T).decision.head == T.pullHead)) = false := by sorry

theorem idle_of_c1 {s : State} {T : Task}
    (h : (!implements T && (joinInputs s.tasks T).2 &&
      (T.state == TaskPassed || T.state == TaskRunning && T.wait == "" && !T.joinBlocked) &&
      (!joinedCurrent s.tasks T || T.state == TaskPassed && ownEvidenceStale s T) && T.«at» != 0) = true) :
    RejoinsIdle s T := by sorry

theorem guard_parts {s : State} {T : Task}
    (h : (T.state != TaskRunning || T.wait != WaitAttestation || !(joinInputs s.tasks T).2 ||
      !(stepAt T T.«at»).2) = false) :
    T.state = TaskRunning ∧ T.wait = WaitAttestation ∧ JoinReady s T ∧ (stepAt T T.«at»).2 = true := by sorry

theorem stands_of_r1 {s : State} {T : Task}
    (h : ((stepRow s T).completed == 0 &&
      ((stepRow s T).decision.state != DecisionApproved || (stepRow s T).decision.person)) = false) :
    WorkStandsDoc s T := by sorry

theorem lets_of_r3 {s : State} {T : Task}
    (h : ((stepAt T T.«at»).1.phase == Reviewing && !onMain T &&
      !((stepRow s T).decision.state == DecisionApproved && (stepRow s T).decision.head == T.pullHead)) = false) :
    ReviewLets s T := by sorry

theorem waiting_of_r2 {s : State} {T : Task} (hw : WaitsReady s T)
    (h : (!implements T &&
      (((stepRow s T).completed == 0 &&
          ((stepRow s T).decision.state != DecisionApproved || (stepRow s T).decision.person)) ||
        ((stepRow s T).verdict == VerdictFail || (stepRow s T).decision.state == DecisionChangesRequested) ||
        !joinedCurrent s.tasks T || ownEvidenceStale s T)) = true) :
    RejoinsWaiting s T := by sorry

theorem moves_of_r2 {s : State} {T : Task} (hw : WaitsSettled s T) (hl : ReviewLets s T)
    (h : (!implements T &&
      (((stepRow s T).completed == 0 &&
          ((stepRow s T).decision.state != DecisionApproved || (stepRow s T).decision.person)) ||
        ((stepRow s T).verdict == VerdictFail || (stepRow s T).decision.state == DecisionChangesRequested) ||
        !joinedCurrent s.tasks T || ownEvidenceStale s T)) = false) :
    MovesOn s T := by sorry

/-! ## What the stale-evidence read reads of a task -/

theorem attestedInputs_view {s s' : State} (ha : s.attests = s'.attests) (h : s.tasks.map view = s'.tasks.map view)
    (t : Task) (p : Int64) : attestedInputs s t p = attestedInputs s' t p := by sorry

/-- What `ownEvidenceStale` answers depends on the plan's attests, the evidence, and the tasks' `view` alone. -/
theorem ownEvidenceStale_congr {s s' : State} (ha : s.attests = s'.attests) (he : s.evidence = s'.evidence)
    (h : s.tasks.map view = s'.tasks.map view) (t : Task) : ownEvidenceStale s t = ownEvidenceStale s' t := by sorry

/-- The finish keeps the plan's attests, the evidence and every task's `view`. -/
theorem finishAttested_evidence (st : Stepping) :
    (finishAttested st).s.tasks.map view = st.s.tasks.map view ∧
      (finishAttested st).s.evidence = st.s.evidence ∧ (finishAttested st).s.attests = st.s.attests := by sorry

/-- The settle's loop reads `ownEvidenceStale` on the tasks the finish left as on its input. -/
theorem ownEvidenceStale_finishAttested (st : Stepping) (t : Task) :
    ownEvidenceStale (finishAttested st).s t = ownEvidenceStale st.s t := by sorry

/-- A task whose own evidence is stale is never made done by the finish: it is not covered (`stale_not_covered`). -/
theorem finishAttested_keeps_stale (st : Stepping) {j : Nat} (hj : j < st.s.tasks.length)
    (hs : ownEvidenceStale st.s (st.s.tasks.getD j default) = true) :
    (finishAttested st).s.tasks.getD j default = st.s.tasks.getD j default := by sorry

/-- A task that enters its review again neither rejoins nor moves on: it waits, its work stands, the rejoin does not
send it back, and its review does not let it through. -/
theorem reenters_not {s : State} {T : Task} (h : ReentersReview s T) :
    ¬ (RejoinsIdle s T ∨ RejoinsWaiting s T) ∧ ¬ MovesOn s T := by sorry

/-- A task that rejoins or moves on does not enter its review again. -/
theorem not_reenters_of_rejoins {s : State} {T : Task} (h : RejoinsIdle s T ∨ RejoinsWaiting s T) :
    ¬ ReentersReview s T := by sorry

theorem not_reenters_of_moves {s : State} {T : Task} (h : MovesOn s T) : ¬ ReentersReview s T := by sorry

/-- A task waiting whose work stands, that the rejoin does not send back, and whose review guard holds enters its
review again. -/
theorem reenters_of_r3 {s : State} {T : Task} (hw : WaitsSettled s T)
    (h2 : (!implements T &&
      (((stepRow s T).completed == 0 &&
          ((stepRow s T).decision.state != DecisionApproved || (stepRow s T).decision.person)) ||
        ((stepRow s T).verdict == VerdictFail || (stepRow s T).decision.state == DecisionChangesRequested) ||
        !joinedCurrent s.tasks T || ownEvidenceStale s T)) = false)
    (h3 : ((stepAt T T.«at»).1.phase == Reviewing && !onMain T &&
      !((stepRow s T).decision.state == DecisionApproved && (stepRow s T).decision.head == T.pullHead)) = true) :
    ReentersReview s T := by sorry

/-- A task that enters its review again stands at a review. -/
theorem reenters_review {s : State} {T : Task} (h : ReentersReview s T) : (stepAt T T.«at»).1.phase = Reviewing := by sorry

/-! ## Where a task is made done -/

theorem getD_set_other {l : List Task} {i j : Nat} {x : Task} (h : j ≠ i) :
    (l.set i x).getD j default = l.getD j default := by sorry

theorem mergeAttested_tasks (st : Stepping) (ti : Nat) :
    (mergeAttested st ti).2.s.tasks = (finishAttested st).s.tasks := by sorry

theorem waitAttestation_other (st : Stepping) {j k : Nat} (hk : k ≠ j) :
    (waitAttestation st j).s.tasks.getD k default = st.s.tasks.getD k default := by sorry

/-- In the pass of a task waiting for its attestation, every other task is left, or, where the merge's gate is read,
is the task the gate's rounds on the stepping leave. -/
theorem passAttested_other (x : Stepping) (j : Nat) (hw : (x.s.tasks.getD j default).wait = WaitAttestation)
    {k : Nat} (hk : k ≠ j) :
    (passAttested x j).2.s.tasks.getD k default = x.s.tasks.getD k default ∨
    (GateRead (x.s.tasks.getD j default) ∧
      (passAttested x j).2.s.tasks.getD k default = (finishAttested x).s.tasks.getD k default) := by sorry

/-- An entry writes the entered task's place in the task list only. -/
theorem entry_tasks {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) : ∃ X : Task, s'.tasks = B.s.tasks.set i X := by sorry

/-- A move from `B` of the task at index `k` leaves every other task of `B`. -/
theorem movesFrom_other {s : State} {B : Stepping} {k : Nat} {c : Handoff} {e : Notice} {w : StepRecord}
    {s' : State} {effs : List Effect} (h : MovesFrom s B k c e w s' effs) {j : Nat} (hj : j ≠ k) :
    s'.tasks.getD j default = B.s.tasks.getD j default := by sorry

/-- A move on of a task waiting for its attestation leaves every other task, or, where the merge's gate is read,
leaves it as the gate's rounds on the stepping at the move leave it. -/
theorem moveOn_other (x : Stepping) (j : Nat) (c : Handoff) (e : Notice) (w : StepRecord)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation) {k : Nat} (hk : k ≠ j) :
    (moveOn x j c e w).s.tasks.getD k default = x.s.tasks.getD k default ∨
    (GateRead (x.s.tasks.getD j default) ∧
      (moveOn x j c e w).s.tasks.getD k default = (finishAttested x).s.tasks.getD k default) := by sorry

theorem DoneInv.start (st : Stepping) : DoneInv st (finishAttested st) := by sorry

theorem DoneInv.rejoin {st x : Stepping} {n : Nat} (h : DoneInv st x) (hn : n < x.s.tasks.length)
    (hi : implements (x.s.tasks.getD n default) = false) : DoneInv st (rejoinAttester x n) := by sorry

/-- The review entered again from `x`: at `x`'s time, an `Entry` of the task at `n`, its wait ended, not moved back
and carrying nothing. -/
theorem reenter_exact (x : Stepping) (n : Nat) (hn : n < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hp : (stepAt (x.s.tasks.getD n default) (x.s.tasks.getD n default).«at»).1.phase = Reviewing) :
    (reenterReview x n).«at» = x.«at» ∧
      Entry x n { x.s.tasks.getD n default with wait := "" } false default "" default []
        (reenterReview x n).s (reenterReview x n).effects := by sorry

/-- The review entered again writes rows of its own task only. -/
theorem rowsOf_reenter (x : Stepping) (n : Nat) (hn : n < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hp : (stepAt (x.s.tasks.getD n default) (x.s.tasks.getD n default).«at»).1.phase = Reviewing)
    {id : String} (hid : (x.s.tasks.getD n default).id ≠ id) : RowsOf id x (reenterReview x n) := by sorry

/-- The review entered again leaves the task at `n` at its place, waiting for nothing or for its agent, running or
waiting for its children, and every other task as it was. -/
theorem reenter_task (x : Stepping) (n : Nat) (hn : n < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hp : (stepAt (x.s.tasks.getD n default) (x.s.tasks.getD n default).«at»).1.phase = Reviewing) :
    ((reenterReview x n).s.tasks.getD n default).«at» = (x.s.tasks.getD n default).«at» ∧
      (((reenterReview x n).s.tasks.getD n default).wait = "" ∨
        ((reenterReview x n).s.tasks.getD n default).wait = WaitAgent) ∧
      (((reenterReview x n).s.tasks.getD n default).state = (x.s.tasks.getD n default).state ∨
        ((reenterReview x n).s.tasks.getD n default).state = TaskAwaitingChildren) ∧
      ∀ k, k ≠ n → (reenterReview x n).s.tasks.getD k default = x.s.tasks.getD k default := by sorry

theorem DoneInv.reenter {st x : Stepping} {n : Nat} (h : DoneInv st x) (hn : n < x.s.tasks.length)
    (hN : (x.s.tasks.map (·.id)).Nodup) (hr : (x.s.tasks.getD n default).state = TaskRunning)
    (hp : (stepAt (x.s.tasks.getD n default) (x.s.tasks.getD n default).«at»).1.phase = Reviewing) :
    DoneInv st (reenterReview x n) := by sorry

theorem DoneInv.move {st x : Stepping} {n : Nat} (h : DoneInv st x) (hX : x = settleAt st n)
    (hxn : x.s.tasks.getD n default = st.s.tasks.getD n default) (hm : MovesOn st.s (st.s.tasks.getD n default))
    (hn : n < st.s.tasks.length) (hxl : n < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup)
    (c : Handoff) (e : Notice) (w : StepRecord) : DoneInv st (moveOn x n c e w) := by sorry

/-- The settle's loop after `n` tasks: `Inv` of ProofsSettle.lean, the tasks made done kept, the rows of the tasks
still to come kept, each task before `n` gone back or moved on by the rule, the stepping `settleAt` names, each task
before `n` settled by its step, and each task made done with its origin. -/
def LoopQ (st : Stepping) (n : Nat) (x : Stepping) : Prop :=
  Inv st (finishAttested st).s.tasks n x ∧
  (∀ k, ((finishAttested st).s.tasks.getD k default).state = TaskDone →
    x.s.tasks.getD k default = (finishAttested st).s.tasks.getD k default) ∧
  (∀ k, n ≤ k → k < st.s.tasks.length → RowsOf (st.s.tasks.getD k default).id st x) ∧
  (∀ k, k < n → Good st k x) ∧ x = settleAt st n ∧
  (∀ k, k < n → SettleStep st k (settleAt st k) (settleAt st (k + 1))) ∧ DoneInv st x

theorem LoopQ.chain {st x y : Stepping} {n : Nat} (h : LoopQ st n x) (hy : y = settleAt st (n + 1))
    (hs : SettleStep st n x y) : ∀ k, k < n + 1 → SettleStep st k (settleAt st k) (settleAt st (k + 1)) := by sorry

theorem LoopQ.skip {st x : Stepping} {n : Nat} (h : LoopQ st n x) (hg : Good st n x)
    (hy : x = settleAt st (n + 1)) (hs : SettleStep st n x x) : LoopQ st (n + 1) x := by sorry

theorem LoopQ.step {st x y : Stepping} {n : Nat} (h : LoopQ st n x) (hI : Inv st (finishAttested st).s.tasks (n + 1) y)
    (hF : Frame n x y) (hR : ∀ k, n + 1 ≤ k → k < st.s.tasks.length → RowsOf (st.s.tasks.getD k default).id x y)
    (hd : ((finishAttested st).s.tasks.getD n default).state ≠ TaskDone) (hg : Good st n y)
    (hy : y = settleAt st (n + 1)) (hs : SettleStep st n x y) (hD : DoneInv st y) : LoopQ st (n + 1) y := by sorry

theorem ids_ne {l : List Task} (hN : (l.map (·.id)).Nodup) {i j : Nat} (hi : i < l.length) (hj : j < l.length)
    (hij : i ≠ j) : (l.getD i default).id ≠ (l.getD j default).id := by sorry

theorem twin {T y : Task} (h : DoneOrSame T y) (l : List Effect) :
    implements y = implements T ∧ stepAt y (firstAttesting y) = stepAt T (firstAttesting T) ∧
      Rejoined y = Rejoined T ∧ (AsksJoin y l ↔ AsksJoin T l) ∧ y.id = T.id := by sorry

theorem settle_loop (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) : LoopQ st (finishAttested st).s.tasks.length (settlePass st) := by sorry

/-! ## The ancestry read the rounds ask -/

theorem AsksRead.grow {s : State} {t : Task} {a b : Stepping} (h : AsksRead s t a.effects) (hg : Grows a b) :
    AsksRead s t b.effects := by sorry

theorem grows_queue (x : Stepping) (s : State) (T : Task) : Grows x (queueAttestationRead x s T) := by sorry

theorem queue_reads (x : Stepping) (s : State) (T : Task) (h : ReadDue s T) :
    AsksRead s T (queueAttestationRead x s T).effects := by sorry

/-- The first round asks the ancestry read of each passed task whose read is due in the settle's input. -/
theorem finishPass_reads (st : Stepping) :
    ∀ k, k < st.s.tasks.length → (st.s.tasks.getD k default).state = TaskPassed →
      ReadDue st.s (st.s.tasks.getD k default) →
      AsksRead st.s (st.s.tasks.getD k default) (finishPass st).effects := by sorry

theorem grows_rejoin (x : Stepping) (n : Nat) : Grows x (rejoinAttester x n) := by sorry

theorem settleBody_grows (settled : State) (t : Task) (x : Stepping) :
    ∀ y, settleBody settled t x = ForInStep.yield y → Grows x y := by sorry

theorem grows_settleAt (st : Stepping) (j : Nat) : Grows (finishAttested st) (settleAt st j) := by sorry

theorem grows_finish (st : Stepping) : Grows (finishPass st) (finishAttested st) := by sorry

/-- The settle asks the ancestry read of each passed task whose read is due in its input. -/
theorem settle_reads (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∀ j, j < st.s.tasks.length → (st.s.tasks.getD j default).state = TaskPassed →
      ReadDue st.s (st.s.tasks.getD j default) →
      AsksRead st.s (st.s.tasks.getD j default) (settlePass st).effects := by sorry

/-- doc.go lines 651-660 for the task `T` at index `j` of the settle's input `st`, left as `outT` with `m` the effects
added: made done where it passed and its attestation is complete; back at its first attesting place, running, its
Pass and JoinAttempt raised and its join asked, where it implements nothing and its join is no longer current, passed
or idle, or waiting at a step whose work stands that failed, requested changes or no longer joins current; and where
it waits at a step whose work stands and neither of those sends it back, its pass read at the merge's gate; and where
it waits at a review whose approval is not of its pull request's head, its review entered again (`ReenteredAt`, the
last clause: R13's stale-pass rerun, LEGION's decision of 2026-12-18 08:34Z on #10082).

doc.go lines 562-569 read the gate on the issue at `T`'s move, after the moves the settle made before it: the stepping
`settleAt st j`. Where the gate is not read (`GateRead`), or is read and opens there (`GateOpensAt`), `T` moves on
(`MovedOn`: its pass recorded, it leaves its place as lines 551-557 say, carrying its row's report) and its step
ends with its row's claim and record; where the gate is read and shut there, `T` still waits for attestation, not
passed.

The fifth clause is the making done read whole: the rounds of lines 651-652 repeated until a round makes none
(`finishedTasks`), a task one of them makes done is that done task at the end. The sixth is the ask of lines 320-322
and 569-570: a passed task whose ancestry read is due has that read asked in the step. The last bounds the making
done: a task done at the end and not in the input was made done where its attestation was complete by the rounds'
reading, by its own move, or by the rounds the merge's gate runs at another task's move (`DoneOrigin`).

"A step's work stands" is doc.go:653's rule (`WorkStandsDoc`), which the copy follows since LEGION's `81211bb4`;
`Witnesses/WorkStandsGap.lean` records the old guard. -/
def AttestRule (st : Stepping) (j : Nat) (outT : Task) (m : List Effect) : Prop :=
  let s := st.s
  let T := st.s.tasks.getD j default
  (T.state = TaskPassed → AttestationComplete s T → outT = { T with state := TaskDone, wait := "" }) ∧
  ((RejoinsIdle s T ∨ RejoinsWaiting s T) → (stepAt T (firstAttesting T)).2 = true →
    outT = Rejoined T ∧ AsksJoin T m) ∧
  (MovesOn s T → (¬ GateRead T ∨ GateOpensAt (settleAt st j) j) →
    EndsStep s T m ∧ MovedOn st j outT (st.effects ++ m)) ∧
  (MovesOn s T → GateRead T → ¬ GateOpensAt (settleAt st j) j →
    outT.wait = WaitAttestation ∧ outT.state ≠ TaskPassed) ∧
  (((finishedTasks s).getD j default).state = TaskDone → outT = (finishedTasks s).getD j default) ∧
  (T.state = TaskPassed → ReadDue s T → AsksRead s T (st.effects ++ m)) ∧
  (outT.state = TaskDone → T.state ≠ TaskDone → DoneOrigin st j) ∧
  (ReentersReview s T → ReenteredAt st j outT (st.effects ++ m))

/-- The settle of the attestations from `st` to `A` as a chain of steppings: it starts from the input after the rounds
of doc.go lines 651-652, whole (`RoundsWrite`: the tasks they leave, their tells and reads, nothing else; so the rest
kept but for told messages and effect ids, `Keeps3` and `AttestFrame`); each task of that list, in order, is settled
by its step (`SettleStep`); and it ends at `A`. Each part is whole, so the chain fixes `A` (`chain_determines`). -/
def SettleChain (st A : Stepping) : Prop :=
  ∃ X : Nat → Stepping, Keeps3 st.s (X 0).s ∧ AttestFrame st (X 0) ∧ (X 0).s.tasks = finishedTasks st.s ∧
    X (finishedTasks st.s).length = A ∧
    (∀ k, k < (finishedTasks st.s).length → SettleStep st k (X k) (X (k + 1))) ∧ RoundsWrite st (X 0)

/-- The copy's settle of the attestations is such a chain. -/
theorem settle_chain (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) : SettleChain st (settlePass st) := by sorry

/-- Where no task of the input rejoins, moves on or enters its review again by the rule, a chain of the pass's steps
leaves every task as the rounds left it, and emits only the rounds' tells and reads. -/
theorem chain_left {st A : Stepping} (hC : SettleChain st A)
    (hL : ∀ k, k < (finishedTasks st.s).length →
      ¬ (RejoinsIdle st.s (st.s.tasks.getD k default) ∨ RejoinsWaiting st.s (st.s.tasks.getD k default)) ∧
        ¬ MovesOn st.s (st.s.tasks.getD k default) ∧ ¬ ReentersReview st.s (st.s.tasks.getD k default)) :
    A.s.tasks = finishedTasks st.s ∧ AttestFrame st A := by sorry

/-- No line has a step at place 0. -/
theorem stepAt_zero (T : Task) : (stepAt T 0).2 = false := by sorry

/-- A task before its first step (place 0) is neither rejoined nor moved on by the settle of the attestations: it
waits for its needs, and its first start is the engine's (`workflow.startReady`), a start and not a return (LEGION's
decision with CHECK, 2026-12-18 15:28Z, INFRA-3570). -/
theorem before_first_step_not_rejoined {s : State} {T : Task} (h0 : T.«at» = 0) :
    ¬ (RejoinsIdle s T ∨ RejoinsWaiting s T) ∧ ¬ MovesOn s T := by sorry

/-- The settle's step of a task before its first step leaves the stepping as it found it: no task before its first
step is rejoined, and none moves on. -/
theorem step_before_first_step {st X Y : Stepping} {k : Nat} (h : SettleStep st k X Y)
    (h0 : (st.s.tasks.getD k default).«at» = 0) : Y = X := by sorry

/-! ## The chain fixes the settle -/

/-- Two whole outputs of an entry, or of a move past the last place, are one. -/
theorem entryOutput_unique {next : State} {last : Core.EffectID} {ra : List AgentOccupant}
    {before suffix : List Effect} {s1 s2 : State} {e1 e2 : List Effect}
    (h1 : EntryOutput next last ra before suffix s1 e1) (h2 : EntryOutput next last ra before suffix s2 e2) :
    s1 = s2 ∧ e1 = e2 := by sorry

theorem two_ways {P Q1 Q2 R1 R2 G : Prop} (a1 : P → Q1) (a2 : ¬ P → R1) (b1 : P → Q2) (b2 : ¬ P → R2)
    (hq : Q1 → Q2 → G) (hr : R1 → R2 → G) : G := by sorry

theorem two_bools {b : Bool} {Q1 Q2 R1 R2 G : Prop} (a1 : b = true → Q1) (a2 : b = false → R1)
    (b1 : b = true → Q2) (b2 : b = false → R2) (hq : Q1 → Q2 → G) (hr : R1 → R2 → G) : G := by sorry

/-- An entry fixes its output: its cases cover every stepping and each states its output whole. -/
theorem entry_unique {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s1 s2 : State} {e1 e2 : List Effect}
    (h1 : Entry B i T' mb c reason ended suffix s1 e1) (h2 : Entry B i T' mb c reason ended suffix s2 e2) :
    s1 = s2 ∧ e1 = e2 := by sorry

/-- A move fixes its output. -/
theorem movesFrom_unique {s : State} {B : Stepping} {i : Nat} {c : Handoff} {e : Notice} {w : StepRecord}
    {s1 s2 : State} {e1 e2 : List Effect} (h1 : MovesFrom s B i c e w s1 e1) (h2 : MovesFrom s B i c e w s2 e2) :
    s1 = s2 ∧ e1 = e2 := by sorry

theorem stepping_eq {a b : Stepping} (hs : a.s = b.s) (he : a.effects = b.effects) (ha : a.«at» = b.«at») :
    a = b := by sorry

/-- A task's move fixes the stepping it leaves. -/
theorem movedStep_unique {st : Stepping} {k : Nat} {X Y1 Y2 : Stepping} (h1 : MovedStep st k X Y1)
    (h2 : MovedStep st k X Y2) : Y1 = Y2 := by sorry

/-- A task's settle fixes the stepping it leaves. -/
theorem settleStep_unique {st : Stepping} {k : Nat} {X Y1 Y2 : Stepping} (h1 : SettleStep st k X Y1)
    (h2 : SettleStep st k X Y2) : Y1 = Y2 := by sorry

/-- doc.go lines 651-663: the chain fixes the settle. Two chains from one input end at one stepping: both start from the
rounds whole, and each task's step fixes the stepping it leaves. -/
theorem chain_determines {st A A' : Stepping} (h : SettleChain st A) (h' : SettleChain st A') : A = A' := by sorry

/-- Where the tasks' ids are distinct, a chain from an attesting input whose tree does not linger is the copy's
settle. -/
theorem chain_is_the_copy {st A : Stepping} (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) (h : SettleChain st A) : A = settlePass st := by sorry

theorem settle_rule (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∃ m, (settlePass st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      AttestRule st j ((settlePass st).s.tasks.getD j default) m := by sorry

/-- R13's stale-pass rerun of a review (LEGION 2026-12-18 08:34Z): where the tasks' ids are distinct, on a plan that
attests and a tree that does not linger, each task in `ReentersReview` enters its review again as any entry is
(`ReenteredAt`), and after the pass stands at its place, no longer waiting for its attestation. -/
theorem reenters_after_pass (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hl : st.s.lingers = false) (j : Nat) (hj : j < st.s.tasks.length)
    (hR : ReentersReview st.s (st.s.tasks.getD j default)) :
    ReenteredAt st j ((settlePass st).s.tasks.getD j default) (settlePass st).effects ∧
      ((settlePass st).s.tasks.getD j default).wait ≠ WaitAttestation ∧
      ((settlePass st).s.tasks.getD j default).«at» = (st.s.tasks.getD j default).«at» := by sorry

/-- LEGION's ruling of 2026-12-19 11:30:16Z (option (a), INFRA-6532; ClassifyJoinWait's case (iii), ProgressProof's
`fj_moves`): where the tasks' ids are distinct, on a plan that attests and a tree that does not linger, a task waiting
for attestation before its first join (`RejoinsUnjoined`: it implements nothing, has no joined head, and its work does
not stand) is rejoined once every input it joins has passed again (its join ready): it is back at its first attesting
place, running, waiting for its join at the next attempt with its Pass raised, and the join is asked. Its first
attesting place is on its line. It is `AttestRule`'s rejoin of a waiting attester whose work does not stand
(`rejoinsWaiting_of_unjoined`). -/
theorem unjoined_rejoins (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hl : st.s.lingers = false) (j : Nat) (hj : j < st.s.tasks.length)
    (hR : RejoinsUnjoined st.s (st.s.tasks.getD j default))
    (hok : (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true) :
    (settlePass st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default) ∧
      ∃ m, (settlePass st).effects = st.effects ++ m ∧ AsksJoin (st.s.tasks.getD j default) m := by sorry

/-- An attesting plan with one task `x` that implements, passed at head `h` with its own head covered, the read having
compared the inputs `x` needs now (none): its attestation is complete. -/
def completeCase : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [{ (default : Task) with
        id := "x", line := [dupStep], «at» := 1, state := TaskPassed, passedHead := "h", joinedHead := "h",
        joinedInputs := [{ key := "head:x", head := "h" }], readComparedKnown := true }] },
    effects := [], «at» := 0 }

/-- An attesting plan where `i` implements and passed at head `h1`, and `a` implements nothing, attests at its one
place and runs idle with a join of no head: its join is ready and no longer current. -/
def rejoinCase : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [
        { (default : Task) with id := "i", line := [dupStep], «at» := 1, state := TaskPassed, passedHead := "h1" },
        { (default : Task) with
          id := "a", needs := ["i"], «at» := 1, state := TaskRunning,
          line := [{ (default : LineStep) with phase := Testing, role := Tester, attests := true }] }] },
    effects := [], «at» := 0 }

/-- An attesting plan where `m` waits for attestation at its implementing place, its last step, before its merge, its
implementer row completed, and `o` is not done: `m`'s move reads the merge's gate, which `o` keeps shut. -/
def gateCase : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [
        { (default : Task) with
          id := "m", «at» := 1, state := TaskRunning, wait := WaitAttestation,
          line := [dupStep, { (default : LineStep) with phase := Merging, role := Merger }] },
        { (default : Task) with id := "o", line := [dupStep], «at» := 1, state := TaskRunning }],
      rows := [{ (default : Row) with task := "m", place := 1, role := Implementer, completed := 1 }] },
    effects := [], «at» := 0 }

/-- `gateCase` with `o` done and `m`'s attestation complete, its head passed and joined at `h`: `m`'s move reads the
merge's gate, which opens. -/
def gateOpenCase : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [
        { (default : Task) with
          id := "m", «at» := 1, state := TaskRunning, wait := WaitAttestation, passedHead := "h", joinedHead := "h",
          joinedInputs := [{ key := "head:m", head := "h" }], readComparedKnown := true,
          line := [dupStep, { (default : LineStep) with phase := Merging, role := Merger }] },
        { (default : Task) with id := "o", line := [dupStep], «at» := 1, state := TaskDone }],
      rows := [{ (default : Row) with task := "m", place := 1, role := Implementer, completed := 1 }] },
    effects := [], «at» := 0 }

/-- Where `T` moves on past its last place, it is left waiting for nothing: done or passed (doc.go line 551). -/
theorem movedOn_last_wait {st : Stepping} {j : Nat} {outT : Task} {effs : List Effect} (h : MovedOn st j outT effs)
    (hl : (st.s.tasks.getD j default).«at» + 1 > Int64.ofNat (st.s.tasks.getD j default).line.length) :
    outT.wait = "" := by sorry

/-- An entry leaves the entered task at the place it enters. -/
theorem entry_task_at {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) (hi : i < B.s.tasks.length) :
    (s'.tasks.getD i default).«at» = T'.«at» := by sorry

/-- A move from `B` of the task at index `k`, its pass `T` with its wait left: past the last place it waits for
nothing; else it stands at the next place. -/
theorem movesFrom_task {s : State} {B : Stepping} {k : Nat} {c : Handoff} {e : Notice} {w : StepRecord}
    {s' : State} {effs : List Effect} {T : Task} (h : MovesFrom s B k c e w s' effs)
    (hB : B.s.tasks.getD k default = { T with wait := "" }) (hk : k < B.s.tasks.length) :
    (T.«at» + 1 > Int64.ofNat T.line.length → (s'.tasks.getD k default).wait = "") ∧
    (¬ T.«at» + 1 > Int64.ofNat T.line.length → (s'.tasks.getD k default).«at» = T.«at» + 1) := by sorry

/-- Past the last place a move leaves the task passed or done (doc.go line 551). -/
theorem movesFrom_last_state {s : State} {B : Stepping} {k : Nat} {c : Handoff} {e : Notice} {w : StepRecord}
    {s' : State} {effs : List Effect} {T : Task} (h : MovesFrom s B k c e w s' effs)
    (hB : B.s.tasks.getD k default = { T with wait := "" }) (hk : k < B.s.tasks.length)
    (hl : T.«at» + 1 > Int64.ofNat T.line.length) :
    (s'.tasks.getD k default).state = TaskPassed ∨ (s'.tasks.getD k default).state = TaskDone := by sorry

end SettleAttest

open SettleFrame SettleAttest

/--
doc.go lines 651-660, one pass of the settle of the attestations (`settlePass`), the pass the settle repeats until a
pass changes nothing (LEGION, 2026-12-18 01:41Z; `settle_repeats` in `SettleFixpoint.lean` states the repeat). On a
plan that does not attest, or a tree that lingers, it is nothing. Else it keeps the keys, `movedAt` and every task's
id, only adds effects `m`, and leaves each task as it was, made done, or, only where it waited for its attestation or
implements nothing, waiting for its attestation, or ended or asked to rejoin by an effect of `m` (`pass_moves_frame`);
and each task does what its rule says (`AttestRule`): a passed task whose attestation is complete is made done; a task
that implements nothing goes back to its first attesting place and its join is asked where its join is no longer
current and it is passed or idle, or where it waits at a step whose work stands and that work failed or requested
changes or its join is no longer current; any other task waiting at a step whose work stands moves on where the
merge's gate, read on the stepping at its move, is not read or opens: its step ends with its row's claim and record
and it leaves its place as a move does (`MovedOn`); where that gate is read and shut, it still waits for attestation.
The chain of the pass's steps (`SettleChain`) states each step whole, so this relation fixes the pass's output
(`SettleDetermined.settle_moves_determines`): it holds of the copy's pass and of nothing else
(`SettleDetermined.settle_moves_is_the_copy`).

Restated for INFRA-6532 on 2026-12-18: the statement read `settleAttestations st`, which was one pass; the settle is
now that pass repeated, so this statement reads the pass, and `settle_repeats` the settle.

`hN` is the input's distinct-task-ids contract, as `settle_moves_frame` takes it.
-/
theorem settle_moves (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    let out := settlePass st
    ((st.s.attests = false ∨ st.s.lingers = true) → out = st) ∧
    out.s.applied = st.s.applied ∧ out.s.movedAt = st.s.movedAt ∧ out.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    ∃ m, out.effects = st.effects ++ m ∧
      (∀ j, out.s.tasks.getD j default = st.s.tasks.getD j default ∨
           out.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
           (((st.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st.s.tasks.getD j default) = false) ∧
            ((out.s.tasks.getD j default).wait = WaitAttestation ∨
             ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st.s.tasks.getD j default).id) ∨
                      (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id) ∨
                      ((f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent ∨ f.kind = EffectAwaitChildren) ∧
                        f.owe.task = (st.s.tasks.getD j default).id)))) ∧
      (st.s.attests = true → st.s.lingers = false →
        (∀ j, j < st.s.tasks.length → AttestRule st j (out.s.tasks.getD j default) m) ∧
        SettleChain st out) := by sorry

/-- The rule's cases are reached: in `completeCase` the passed task's attestation is complete and it is made done; in
`rejoinCase` task `a` goes back to its first attesting place and its join is asked; in `soloCase` the task waiting for
its attestation moves on where no gate is read, its step ends and it is left waiting for nothing; in `gateOpenCase`
the gate is read on the stepping at the move and opens, and the task moves on to its merge; in `gateCase` the gate is
read and shut, the task still waits for attestation and its step does not end. -/
theorem settle_moves_rule_coverage :
    AttestationComplete completeCase.s (completeCase.s.tasks.getD 0 default) ∧
    ((settlePass completeCase).s.tasks.getD 0 default).state = TaskDone ∧
    RejoinsIdle rejoinCase.s (rejoinCase.s.tasks.getD 1 default) ∧
    (settlePass rejoinCase).s.tasks.getD 1 default = Rejoined (rejoinCase.s.tasks.getD 1 default) ∧
    (settlePass rejoinCase).effects.any (fun f => f.kind == EffectJoin && f.join.task == "a") = true ∧
    SettleAttest.MovesOn soloCase.s (soloCase.s.tasks.getD 0 default) ∧ ¬ GateRead (soloCase.s.tasks.getD 0 default) ∧
    (settlePass soloCase).effects.any (fun f => f.kind == EffectEndStep && f.step.task == "x") = true ∧
    ((settlePass soloCase).s.tasks.getD 0 default).wait = "" ∧
    SettleAttest.MovesOn gateOpenCase.s (gateOpenCase.s.tasks.getD 0 default) ∧
    GateRead (gateOpenCase.s.tasks.getD 0 default) ∧ GateOpensAt (settleAt gateOpenCase 0) 0 ∧
    (settlePass gateOpenCase).effects.any (fun f => f.kind == EffectEndStep && f.step.task == "m") = true ∧
    ((settlePass gateOpenCase).s.tasks.getD 0 default).«at» = 2 ∧
    SettleAttest.MovesOn gateCase.s (gateCase.s.tasks.getD 0 default) ∧ GateRead (gateCase.s.tasks.getD 0 default) ∧
    ¬ GateOpensAt (settleAt gateCase 0) 0 ∧
    ((settlePass gateCase).s.tasks.getD 0 default).wait = WaitAttestation ∧
    (settlePass gateCase).effects.any (fun f => f.kind == EffectEndStep && f.step.task == "m") = false := by sorry

namespace Acceptance.Settle

/-- The body of `Workflow.settle_moves` for the input `st` and the output `out` (`settleMovesFor_copy` checks it is the
statement word for word). -/
def MovesBody (st out : Stepping) : Prop :=
    ((st.s.attests = false ∨ st.s.lingers = true) → out = st) ∧
    out.s.applied = st.s.applied ∧ out.s.movedAt = st.s.movedAt ∧ out.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    ∃ m, out.effects = st.effects ++ m ∧
      (∀ j, out.s.tasks.getD j default = st.s.tasks.getD j default ∨
           out.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
           (((st.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st.s.tasks.getD j default) = false) ∧
            ((out.s.tasks.getD j default).wait = WaitAttestation ∨
             ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st.s.tasks.getD j default).id) ∨
                      (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id) ∨
                      ((f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent ∨ f.kind = EffectAwaitChildren) ∧
                        f.owe.task = (st.s.tasks.getD j default).id)))) ∧
      (st.s.attests = true → st.s.lingers = false →
        (∀ j, j < st.s.tasks.length → AttestRule st j (out.s.tasks.getD j default) m) ∧
        SettleChain st out)

end Acceptance.Settle


end Workflow

end ProgressLine
