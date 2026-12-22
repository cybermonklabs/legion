import Cores.ProgressLine.Workflow.RejoinMono

namespace ProgressLine
open _root_.Workflow

/-!
# A pass that moves no task leaves a state the next pass keeps (INFRA-6532, #10082)

The settle of the attestations repeats its pass until a pass changes nothing (LEGION, 2026-12-18 01:41Z). This module
proves the step the bound (`SettleFixpoint.settle_bound`) needs: where the pass from `x` moves no task on (`NoMove`:
each task the rule moves on is held at the merge's gate, and no task enters its review again, R13's stale-pass rerun of
LEGION 2026-12-18 08:34Z), the pass from its output changes nothing (`pass_after_still`).

The finish leaves its state *finished* (`Finished`): no passed task's attestation complete (`Stable`), every tell of
an input's head that state calls for told (`TellsDone`), and every ancestry read it calls for asked (`ReadsDone`); the
rounds on a finished state change nothing (`rounds_finished`). A pass that moves no task keeps its state finished: a
rejoin only lowers what the readers read (`RejoinMono`), and a hold's gate read on a finished state is its ancestry read
alone. So the next pass's finish changes nothing; its rule rejoins nothing (a task the rule rejoins on the output was
rejoined by the pass, and a rejoined task waits for its join), enters no review again (such a task on the output is
one on the input, which the pass does not have), and each task it moves on is one the pass held, whose gate stays shut
(a rejoin opens no gate) and whose ancestry read is asked already.
-/

namespace Workflow

namespace SettleStill

open SettleFrame SettleAttest RejoinMono

set_option linter.unusedSimpArgs false

/-! ## Loops whose every pass leaves a mark later passes keep -/

theorem forIn_after {α β : Type} (I : β → Prop) (Q : α → β → Prop) (f : α → β → Id (ForInStep β))
    (hstep : ∀ a b, I b → ∃ b', f a b = .yield b' ∧ I b' ∧ Q a b' ∧ ∀ c, Q c b → Q c b') :
    ∀ (L : List α) (init : β), I init →
      I (forIn L init f) ∧ (∀ a ∈ L, Q a (forIn L init f)) ∧ ∀ c, Q c init → Q c (forIn L init f)
  := by sorry

theorem foldl_after {α β : Type} (I : β → Prop) (Q : α → β → Prop) (f : β → α → β)
    (hstep : ∀ a b, I b → I (f b a) ∧ Q a (f b a) ∧ ∀ c, Q c b → Q c (f b a)) :
    ∀ (L : List α) (init : β), I init →
      I (L.foldl f init) ∧ (∀ a ∈ L, Q a (L.foldl f init)) ∧ ∀ c, Q c init → Q c (L.foldl f init)
  := by sorry

theorem foldl_fixed {α β : Type} (f : β → α → β) (b : β) :
    ∀ (L : List α), (∀ a ∈ L, f b a = b) → L.foldl f b = b
  := by sorry

/-! ## Tasks with some rejoined that implement nothing and are not done -/

/-- `b` is `a` with some tasks rejoined, each implementing nothing and not done. -/
def RejoinI (a b : List Task) : Prop :=
  a.length = b.length ∧ ∀ i, b.getD i default = a.getD i default ∨
    (implements (a.getD i default) = false ∧ isDone (a.getD i default) = false ∧
      b.getD i default = Rejoined (a.getD i default))

theorem RejoinI.le {a b : List Task} (h : RejoinI a b) : RejoinLe a b := by sorry

theorem RejoinI.refl (a : List Task) : RejoinI a a := by sorry

theorem rejoinI_of_eq {a b : List Task} (h : b = a) : RejoinI a b := by sorry

/-- An element of `b` that is not rejoined is `a`'s at its index. -/
theorem RejoinI.mem {a b : List Task} (h : RejoinI a b) {u : Task} (hu : u ∈ b) :
    ∃ i, i < a.length ∧ (u = a.getD i default ∨
      implements (a.getD i default) = false ∧ isDone (a.getD i default) = false ∧ u = Rejoined (a.getD i default)) := by sorry

theorem getD_mem {l : List Task} {i : Nat} (h : i < l.length) : l.getD i default ∈ l := by sorry

theorem RejoinI.taskOf {a b : List Task} (h : RejoinI a b) (id : String) :
    (Workflow.taskOf b id).2 = (Workflow.taskOf a id).2 ∧
      ((Workflow.taskOf b id).1 = (Workflow.taskOf a id).1 ∨
        implements (Workflow.taskOf a id).1 = false ∧ isDone (Workflow.taskOf a id).1 = false ∧
          (Workflow.taskOf b id).1 = Rejoined (Workflow.taskOf a id).1) := by sorry

/-! ## A state whose passed tasks are none of them complete -/

/-- No passed task of `s` has its attestation complete: a round makes none done. -/
def Stable (s : State) : Prop := ∀ T ∈ s.tasks, T.state = TaskPassed → ¬ AttestationComplete s T

theorem roundOf_stable {s : State} (h : Stable s) : SettleAttest.roundOf s s.tasks = s.tasks := by sorry

theorem stable_of_roundOf {s : State} (h : SettleAttest.roundOf s s.tasks = s.tasks) : Stable s := by sorry

/-- A rejoin keeps a state stable. -/
theorem stable_rej {sa sb : State} (h : Rej sa sb) (hs : Stable sa) : Stable sb := by sorry

/-- Two states whose tasks, evidence and plan agree read every task's attestation alike. -/
theorem complete_congr {sa sb : State} (ht : sb.tasks = sa.tasks) (he : sb.evidence = sa.evidence)
    (ha : sb.attests = sa.attests) (t : Task) : AttestationComplete sb t ↔ AttestationComplete sa t := by sorry

theorem stable_congr {sa sb : State} (ht : sb.tasks = sa.tasks) (he : sb.evidence = sa.evidence)
    (ha : sb.attests = sa.attests) (h : Stable sa) : Stable sb := by sorry

theorem gateOpen_congr {sa sb : State} (ht : sb.tasks = sa.tasks) (he : sb.evidence = sa.evidence)
    (ha : sb.attests = sa.attests) (t : Task) : GateOpen sb t ↔ GateOpen sa t := by sorry

/-! ## What a tell and a read write -/

/-- `b` is `a` but for more told messages, its last effect id and more effects. -/
def Told3 (a b : Stepping) : Prop :=
  b.s = { a.s with told := b.s.told, lastEffect := b.s.lastEffect } ∧ (∀ T ∈ a.s.told, T ∈ b.s.told) ∧
    ∃ l, b.effects = a.effects ++ l

theorem Told3.refl (a : Stepping) : Told3 a a := by sorry

theorem Told3.trans {a b c : Stepping} (h1 : Told3 a b) (h2 : Told3 b c) : Told3 a c := by sorry

theorem Told3.tasks {a b : Stepping} (h : Told3 a b) : b.s.tasks = a.s.tasks := by sorry

theorem Told3.runs {a b : Stepping} (h : Told3 a b) : b.s.runs = a.s.runs := by sorry

theorem Told3.evidence {a b : Stepping} (h : Told3 a b) : b.s.evidence = a.s.evidence := by sorry

theorem Told3.attests {a b : Stepping} (h : Told3 a b) : b.s.attests = a.s.attests := by sorry

theorem Told3.issue {a b : Stepping} (h : Told3 a b) : b.s.issue = a.s.issue := by sorry

theorem Told3.generation {a b : Stepping} (h : Told3 a b) : b.s.generation = a.s.generation := by sorry

theorem told3_emit (a : Stepping) (e : Effect) : Told3 a (emit a e).2 := by sorry

theorem told3_queue (st : Stepping) (s : State) (t : Task) : Told3 st (queueAttestationRead st s t) := by sorry

/-! ## The tells -/

/-- The place whose run's worker hears an input's head, for the waiting task `t`. -/
def tellPlace (t : Task) : Int64 :=
  if (t.state == TaskPassed || t.wait == WaitAttestation) = true then lastImplementation t else t.«at»

/-- The told record of an input's head for the waiting task `id`. -/
def toldOf (s : State) (id input source verdict head : String) : Told :=
  { kind := ToldInputHead, key := s!"{s.issue}:{s.generation}:{id}:{input}:{source}:{verdict}:{head}" }

/-- The waiting task `t` hears input heads: it implements, stands at a place, runs or passed, and a run of its place
was given. -/
def Hears (runs : List Run) (t : Task) : Prop :=
  (!implements t || t.«at» == 0 || !(t.state == TaskRunning || t.state == TaskPassed)) = false ∧
    (inputHeadRecipient runs t (tellPlace t)).2 = true

/-- `told` holds every tell of the input `input`'s head that `s` calls for. -/
def TellsIn (s : State) (told : List Told) (input source verdict head : String) : Prop :=
  ∀ id ∈ tasksWaitingOn s.tasks input, Hears s.runs (Workflow.taskOf s.tasks id).1 →
    toldOf s id input source verdict head ∈ told

theorem TellsIn.congr {s s' : State} {told told' : List Told} {input source verdict head : String}
    (h : TellsIn s told input source verdict head) (ht : s'.tasks = s.tasks) (hr : s'.runs = s.runs)
    (hi : s'.issue = s.issue) (hg : s'.generation = s.generation) (hT : ∀ T ∈ told, T ∈ told') :
    TellsIn s' told' input source verdict head := by sorry

/-- Where every tell is told already, `tellInputHead` changes nothing. -/
theorem tell_noop (z : Stepping) (input source verdict head : String)
    (h : TellsIn z.s z.s.told input source verdict head) : tellInputHead z input source verdict head = z := by sorry

/-! ## The reads -/

/-- The ancestry read of `t`'s head on `s`, naming the entry of its run at its place. -/
def readOf (s : State) (t : Task) : ReadInputs :=
  { task := t.id, attempt := t.joinAttempt, position := t.«at», entry := (latestRunAt s.runs t.id t.«at»).1.entry }

/-- The read of `t`'s head on `s` is asked in `effects` where it is due: its needs done, no read of its own head
standing for the inputs it needs now (`readStands`, main's `ReadStands`, #9982), a run of it at its place. -/
def ReadAsked (effects : List Effect) (s : State) (t : Task) : Prop :=
  inputsDone s.tasks t = true → readStands s t = false → (latestRunAt s.runs t.id t.«at»).2 = true →
    effects.any (fun e => e.kind == EffectReadInputs && e.inputs == readOf s t) = true

theorem queue_noop {st : Stepping} {s : State} {t : Task} (h : ReadAsked st.effects s t) :
    queueAttestationRead st s t = st := by sorry

theorem queue_asks (st : Stepping) (s : State) (t : Task) : ReadAsked (queueAttestationRead st s t).effects s t := by sorry

/-- A read stands on states that agree on their tasks and evidence. -/
theorem readStands_congr {s s' : State} {t : Task} (ht : s'.tasks = s.tasks) (he : s'.evidence = s.evidence) :
    readStands s' t = readStands s t := by sorry

theorem ReadAsked.mono {e e' : List Effect} {s s' : State} {t : Task} (h : ReadAsked e s t) (he : ∃ l, e' = e ++ l)
    (hr : s'.runs = s.runs) (hd : inputsDone s'.tasks t = true → inputsDone s.tasks t = true)
    (hs : inputsDone s'.tasks t = true → readStands s' t = false → readStands s t = false) : ReadAsked e' s' t := by sorry

/-! ## A finished state -/

/-- Every tell of an input's head that `c` calls for is told. -/
def TellsDone (c : Stepping) : Prop :=
  ∀ t ∈ c.s.tasks, implements t = true → stepsPassed t = true → ∀ a ∈ c.s.evidence,
    a.task = t.id → a.sourceHead = t.passedHead → a.verdict = VerdictPass →
      TellsIn c.s c.s.told t.id t.passedHead "passed" a.readHead

/-- Every ancestry read of a passed task that `c` calls for is asked. -/
def ReadsDone (c : Stepping) : Prop := ∀ t ∈ c.s.tasks, t.state = TaskPassed → ReadAsked c.effects c.s t

/-- `c` is finished: a round on it makes no task done, tells nothing and reads nothing. -/
def Finished (c : Stepping) : Prop := Stable c.s ∧ TellsDone c ∧ ReadsDone c

theorem roundTells_finished {c : Stepping} (h : TellsDone c) : roundTells c = c := by sorry

theorem roundReads_finished {c : Stepping} (h : ReadsDone c) : roundReads c.s c = c := by sorry

/-- **The rounds on a finished state change nothing.** -/
theorem rounds_finished {c : Stepping} (h : Finished c) (m : Nat) : roundsWritten (m + 1) c = c := by sorry

theorem finish_finished {c : Stepping} (h : Finished c) : finishAttested c = c := by sorry

/-! ## Effects only grow -/

/-- `b` holds `a`'s effects and more after them. -/
def Ext (a b : Stepping) : Prop := ∃ l, b.effects = a.effects ++ l

theorem Ext.refl (a : Stepping) : Ext a a := by sorry

theorem Ext.trans {a b c : Stepping} (h1 : Ext a b) (h2 : Ext b c) : Ext a c := by sorry

theorem Ext.le {a b : Stepping} (h : Ext a b) : a.effects.length ≤ b.effects.length := by sorry

/-! ## The rounds' count of done tasks -/

theorem doneCount_cons (t : Task) (ts : List Task) :
    doneCount (t :: ts) = (if t.state == TaskDone then 1 else 0) + doneCount ts := by sorry

/-- A map that makes some tasks done that were not, and leaves the others, raises the count of done tasks by as many,
and leaves the list as it was where the count stays. -/
theorem doneCount_map (f : Task → Task) (hf : ∀ T, f T = T ∨ T.state ≠ TaskDone ∧ (f T).state = TaskDone) :
    ∀ ts : List Task, doneCount ts ≤ doneCount (ts.map f) ∧ (doneCount (ts.map f) = doneCount ts → ts.map f = ts)
  := by sorry

theorem finished_cases (s : State) (T : Task) :
    finished s T = T ∨ T.state ≠ TaskDone ∧ (finished s T).state = TaskDone := by sorry

theorem roundOf_count (s : State) (ts : List Task) :
    doneCount ts ≤ doneCount (SettleAttest.roundOf s ts) ∧
      (doneCount (SettleAttest.roundOf s ts) = doneCount ts → SettleAttest.roundOf s ts = ts) := by sorry

theorem roundWritten_tasks (X : Stepping) : (roundWritten X).s.tasks = SettleAttest.roundOf X.s X.s.tasks := by sorry

/-! ## The pass's steppings -/

theorem settleAt_zero (st : Stepping) : settleAt st 0 = finishAttested st := by sorry

theorem ext_settleAt_succ (st : Stepping) {k : Nat} (hk : k < (finishAttested st).s.tasks.length) :
    Ext (settleAt st k) (settleAt st (k + 1)) := by sorry

theorem ext_settleAt (st : Stepping) {i j : Nat} (hij : i ≤ j) (hj : j ≤ (finishAttested st).s.tasks.length) :
    Ext (settleAt st i) (settleAt st j) := by sorry

theorem waitAttestation_waiting (X : Stepping) (k : Nat) (hw : (X.s.tasks.getD k default).wait = WaitAttestation) :
    waitAttestation X k = X := by sorry

/-! ## What the rounds tell and read -/

theorem told_emit_tell (b : Stepping) (T : Told) (e : Effect) :
    (emit { b with s.told := putTold b.s.told T } e).2.s.told = putTold b.s.told T := by sorry

theorem told3_tellStep (b : Stepping) (T : Told) (e : Effect) :
    Told3 b (emit { b with s.told := putTold b.s.told T } e).2 := by sorry

/-- `tellInputHead` tells every tell it calls for, and keeps the rest. -/
theorem tell_marks (st : Stepping) (input source verdict head : String) :
    Told3 st (tellInputHead st input source verdict head) ∧
      TellsIn st.s (tellInputHead st input source verdict head).s.told input source verdict head := by sorry

/-- The tells of a round from `X` tell every tell `X` calls for. -/
theorem roundTells_marks (X : Stepping) :
    Told3 X (roundTells X) ∧ ∀ t ∈ X.s.tasks, implements t = true → stepsPassed t = true → ∀ a ∈ X.s.evidence,
      a.task = t.id → a.sourceHead = t.passedHead → a.verdict = VerdictPass →
        TellsIn X.s (roundTells X).s.told t.id t.passedHead "passed" a.readHead := by sorry

/-- The reads of a round on `s` ask every read `s` calls for. -/
theorem roundReads_marks (s : State) (Y : Stepping) :
    Told3 Y (roundReads s Y) ∧ ∀ t ∈ s.tasks, t.state = TaskPassed → ReadAsked (roundReads s Y).effects s t := by sorry

/-- Where `b` is `a` but for told messages and effects, `b` is finished where `a` is. -/
theorem finished_told3 {a b : Stepping} (h : Finished a) (h3 : Told3 a b) : Finished b := by sorry

/-- A round that makes no task done leaves a finished state. -/
theorem finished_roundWritten (X : Stepping) (hX : SettleAttest.roundOf X.s X.s.tasks = X.s.tasks) :
    Finished (roundWritten X) := by sorry

theorem doneCount_le (ts : List Task) : doneCount ts ≤ ts.length := by sorry

theorem roundOf_length (s : State) (ts : List Task) : (SettleAttest.roundOf s ts).length = ts.length := by sorry

/-- **The rounds leave a finished state** where they have fuel for every task not yet done. -/
theorem finished_rounds : ∀ (n : Nat) (X : Stepping), X.s.tasks.length ≤ n + doneCount X.s.tasks →
    Finished (roundsWritten (n + 1) X)
  := by sorry

/-- **The finish leaves a finished state.** -/
theorem finished_finish (X : Stepping) : Finished (finishAttested X) := by sorry

/-! ## A rejoin keeps a state finished -/

theorem forIn_congr_map {α β : Type} (g : Task → α) {a b : List Task} (h : a.map g = b.map g) (init : β)
    (f : Task → β → Id (ForInStep β)) (hf : ∀ u v r, g u = g v → f u r = f v r) :
    forIn a init f = forIn b init f := by sorry

theorem RejoinI.needs {a b : List Task} (h : RejoinI a b) :
    b.map (fun u => (u.id, u.needs)) = a.map (fun u => (u.id, u.needs)) := by sorry

theorem needingPass_rej {a b : List Task} (h : RejoinI a b) (needing : List String) :
    needingPass b needing = needingPass a needing := by sorry

theorem growNeeding_rej {a b : List Task} (h : RejoinI a b) :
    ∀ (n : Nat) (needing : List String), growNeeding b n needing = growNeeding a n needing
  := by sorry

/-- The ids `tasksWaitingOn` lists are those of the tasks that satisfy its test, in order. -/
theorem waitingLoop (needing : List String) (task : String) :
    ∀ (ts : List Task) (acc : List String),
      (forIn ts acc fun (t : Task) (r : List String) =>
        if (t.id != task && needing.contains t.id && !isDone t) = true then
          (pure (ForInStep.yield (r ++ [t.id])) : Id (ForInStep (List String)))
        else pure (ForInStep.yield r)) =
      acc ++ (ts.filter fun t => t.id != task && needing.contains t.id && !isDone t).map (·.id)
  := by sorry

theorem tasksWaitingOn_eq (ts : List Task) (task : String) :
    tasksWaitingOn ts task =
      (ts.filter fun t => t.id != task && (growNeeding ts (ts.length + 1) [task]).contains t.id && !isDone t).map
        (·.id) := by sorry

theorem mem_tasksWaitingOn {ts : List Task} {task id : String} :
    id ∈ tasksWaitingOn ts task ↔ ∃ t ∈ ts, t.id = id ∧
      (t.id != task && (growNeeding ts (ts.length + 1) [task]).contains t.id && !isDone t) = true := by sorry

theorem waitingOn_rej {a b : List Task} (h : RejoinI a b) {task id : String}
    (hid : id ∈ tasksWaitingOn b task) : id ∈ tasksWaitingOn a task := by sorry

theorem TellsIn.rejoin {s s' : State} {told told' : List Told} {input source verdict head : String}
    (h : TellsIn s told input source verdict head) (ht : RejoinI s.tasks s'.tasks) (hr : s'.runs = s.runs)
    (hi : s'.issue = s.issue) (hg : s'.generation = s.generation) (hT : ∀ T ∈ told, T ∈ told') :
    TellsIn s' told' input source verdict head := by sorry

/-- A rejoin of a task that implements nothing and is not done keeps a state finished. -/
theorem finished_rejoin {c : Stepping} {k : Nat} (h : Finished c) (hk : k < c.s.tasks.length)
    (hi : implements (c.s.tasks.getD k default) = false) (hd : isDone (c.s.tasks.getD k default) = false) :
    Finished (rejoinedFrom c k) := by sorry

/-! ## A pass that moves no task on -/

/-- The pass from `x` moves no task on: each task the rule moves on is held at the merge's gate, and no task enters
its review again. -/
def NoMove (x : Stepping) : Prop :=
  (∀ k, k < x.s.tasks.length → SettleAttest.MovesOn x.s (x.s.tasks.getD k default) →
    GateRead (x.s.tasks.getD k default) ∧ ¬ GateOpensAt (settleAt x k) k) ∧
  ∀ k, k < x.s.tasks.length → ¬ ReentersReview x.s (x.s.tasks.getD k default)

/-- Task `j` of `x` rejoins by the rule, its first attesting place on its line. -/
def RuleRejoins (x : Stepping) (j : Nat) : Prop :=
  (RejoinsIdle x.s (x.s.tasks.getD j default) ∨ RejoinsWaiting x.s (x.s.tasks.getD j default)) ∧
    (stepAt (x.s.tasks.getD j default) (firstAttesting (x.s.tasks.getD j default))).2 = true

instance (x : Stepping) (j : Nat) : Decidable (RuleRejoins x j) := by unfold RuleRejoins; infer_instance

/-- What the pass from `x` leaves of task `j` of the finish's output: rejoined where the rule rejoins it, else as the
finish left it. -/
def after (x : Stepping) (j : Nat) : Task :=
  if RuleRejoins x j then Rejoined ((finishAttested x).s.tasks.getD j default)
  else (finishAttested x).s.tasks.getD j default

/-- What the pass's readers read of a state but its tasks, told messages, owed starts and effects. -/
structure Keeps (a b : State) : Prop where
  evidence : b.evidence = a.evidence
  attests : b.attests = a.attests
  runs : b.runs = a.runs
  issue : b.issue = a.issue
  generation : b.generation = a.generation
  rows : b.rows = a.rows
  lingers : b.lingers = a.lingers

theorem Keeps.told3 {a b : Stepping} (h : Told3 a b) : Keeps a.s b.s := by sorry

theorem Keeps.trans {a b c : State} (h1 : Keeps a b) (h2 : Keeps b c) : Keeps a c := by sorry

theorem keeps_finish (x : Stepping) : Keeps x.s (finishAttested x).s := by sorry

/-- The stepping the pass from `x` holds at task `k`, for a pass that moves no task: each task before `k` as the pass
leaves it (`after`), each other as the finish left it; finished; the rest kept. -/
def Claim (x : Stepping) (k : Nat) (c : Stepping) : Prop :=
  c.s.tasks.length = x.s.tasks.length ∧
  (∀ j, j < x.s.tasks.length →
    c.s.tasks.getD j default = if j < k then after x j else (finishAttested x).s.tasks.getD j default) ∧
  Finished c ∧ Keeps x.s c.s

theorem rule_finish {x : Stepping} {k : Nat} (hk : k < x.s.tasks.length)
    (hr : RejoinsIdle x.s (x.s.tasks.getD k default) ∨ RejoinsWaiting x.s (x.s.tasks.getD k default)) :
    (finishAttested x).s.tasks.getD k default = x.s.tasks.getD k default := by sorry

theorem moves_finish {x : Stepping} {k : Nat} (hm : SettleAttest.MovesOn x.s (x.s.tasks.getD k default)) :
    (finishAttested x).s.tasks.getD k default = x.s.tasks.getD k default := by sorry

theorem moves_not_rule {s : State} {t : Task} (hm : SettleAttest.MovesOn s t) : ¬ (RejoinsIdle s t ∨ RejoinsWaiting s t) := by sorry

/-- One step of a pass that moves no task keeps `Claim`; a held task's step is its ancestry read alone, which the gate
asks only of a task not on main (Go's gate, LEGION's ruling (B) of 2026-12-19 21:37:45Z: a task on main can be held,
and no read of it is asked, rule 7b). -/
theorem claim_step {x c c' : Stepping} {k : Nat} (hk : k < x.s.tasks.length) (hm : NoMove x)
    (hQ : Claim x k c) (hc : c = settleAt x k) (hs : SettleStep x k c c') :
    Claim x (k + 1) c' ∧
      (SettleAttest.MovesOn x.s (x.s.tasks.getD k default) → onMain (x.s.tasks.getD k default) = false →
        c' = queueAttestationRead c c.s (x.s.tasks.getD k default)) := by sorry

theorem claim_zero (x : Stepping) : Claim x 0 (settleAt x 0) := by sorry

theorem claim_all {x : Stepping} (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hl : x.s.lingers = false) (hm : NoMove x) :
    ∀ k, k ≤ x.s.tasks.length → Claim x k (settleAt x k) := by sorry

/-! ## The pass after a pass that moved no task -/

theorem getD_out {l : List Task} {i : Nat} (h : l.length ≤ i) : l.getD i default = default := by sorry

/-- Where `c` holds each task before `k` as the pass leaves it and each other as the finish left it, and `y` holds each
as the pass leaves it, `y` is `c` with some tasks rejoined. -/
theorem rejoinLe_claim {x c y : Stepping} {k : Nat} (hc : Claim x k c) (hy : Claim x x.s.tasks.length y) :
    RejoinLe c.s.tasks y.s.tasks := by sorry

theorem keeps_rej {x c y : Stepping} {k : Nat} (hc : Claim x k c) (hy : Claim x x.s.tasks.length y) :
    Rej c.s y.s := by sorry

/-- Each task the pass rejoined after `c` implements nothing: the rule's clauses take only such a task. -/
theorem claim_rej_implements {x c y : Stepping} {k : Nat} (hc : Claim x k c) (hy : Claim x x.s.tasks.length y) :
    ∀ i, y.s.tasks.getD i default ≠ c.s.tasks.getD i default → implements (c.s.tasks.getD i default) = false := by sorry

/-- The pass's readers read a task the pass leaves as `x` holds it alike on its output and on `x`. -/
theorem joinInputs_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) (t : Task)
    (hr : (joinInputs y.s.tasks t).2 = true) : joinInputs y.s.tasks t = joinInputs x.s.tasks t := by sorry

theorem joinedCurrent_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) (t : Task)
    (hr : (joinInputs y.s.tasks t).2 = true) : joinedCurrent y.s.tasks t = joinedCurrent x.s.tasks t := by sorry

theorem stepRow_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) (t : Task) :
    SettleAttest.stepRow y.s t = SettleAttest.stepRow x.s t := by sorry

theorem ready_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task} (h : JoinReady y.s t) :
    JoinReady x.s t := by sorry

/-- The stale-evidence read reads alike on the pass's output and on `x`: the finish keeps it, and so does a rejoin. -/
theorem stale_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) (t : Task) :
    ownEvidenceStale y.s t = ownEvidenceStale x.s t := by sorry

theorem idle_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task} (h : RejoinsIdle y.s t) :
    RejoinsIdle x.s t := by sorry

theorem settled_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task} (h : WaitsSettled y.s t) :
    WaitsSettled x.s t := by sorry

theorem waitsReady_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task} (h : WaitsReady y.s t) :
    WaitsReady x.s t := by sorry

theorem waiting_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task} (h : RejoinsWaiting y.s t) :
    RejoinsWaiting x.s t := by sorry

theorem moves_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task} (h : SettleAttest.MovesOn y.s t) :
    SettleAttest.MovesOn x.s t := by sorry

theorem reenters_back {x y : Stepping} (hy : Claim x x.s.tasks.length y) {t : Task} (h : ReentersReview y.s t) :
    ReentersReview x.s t := by sorry

theorem no_rule_rejoined {s : State} {t : Task} (h : RejoinsIdle s (Rejoined t) ∨ RejoinsWaiting s (Rejoined t)) :
    False := by sorry

/-- **A pass that moves no task on leaves a state the next pass keeps.** Its finish changes nothing (the state is
finished: `Finished`); its rule rejoins nothing (a task it would rejoin on the output, the pass rejoined, and a rejoined
task waits for its join); it enters no review again (such a task on the output is the input's task, which `NoMove`
excludes); and each task it moves on is one the pass held, whose gate stays shut, since a rejoin opens no gate
(`gateOpen_rej`), and whose ancestry read the hold asked. -/
theorem pass_after_still (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hl : x.s.lingers = false) (hm : NoMove x) : settlePass (settlePass x) = settlePass x := by sorry

end SettleStill

end Workflow

end ProgressLine
