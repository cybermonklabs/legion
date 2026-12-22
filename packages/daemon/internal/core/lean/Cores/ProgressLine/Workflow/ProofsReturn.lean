import Cores.ProgressLine.Workflow.ProofsAttest

namespace ProgressLine
open _root_.Workflow

/-!
# What a return of failed inputs does to the tasks: `returnAttested`'s `returnInputs`

`Proofs.lean` needs, of a failed report on an attesting plan, what `returnAttested` writes besides its
tells (`returnAttested_tells`, in `ProofsAttest.lean`): the reporting task waits for attestation at
the place it stood, every failed input that is revocable goes back to its last implementing step, and no
other task changes.

Of the effects, `returnInputStep_effects` accounts for each returned input: `enter`'s effects for it,
with the failure details written by `oweFailedFrom` from where `enter`'s effects start.
`LastReturnedOwe` says what that search must do: the input's last `owe_task` there, and no other
effect, carries them.

The loop finds each input with `taskIndex`, which answers index 0 on a miss, and `enter` writes at
`taskIndex` of the task it enters. So the proof first shows that every id `failedInputs` names under
`!implements t` is a task id of the state (`failedInputs_found`), and that the loop keeps the list of
ids, so each write lands on the task of that id.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-! ## `taskIndex` reads only the ids -/

def firstIndex (id : String) : List String → Option Nat
  | [] => none
  | x :: xs => if x == id then some 0 else (firstIndex id xs).map (· + 1)

theorem taskIndex_loop (id : String) : ∀ (ts : List Task) (i : Nat),
    (Id.run (forIn ts ((none : Option (Nat × Bool)), i) fun t __s =>
        if (t.id == id) = true then pure (ForInStep.done (some (__s.snd, true), __s.snd))
        else pure (ForInStep.yield (none, __s.snd + 1)))).fst =
      (firstIndex id (ts.map (·.id))).map fun k => (i + k, true)
  := by sorry

theorem taskIndex_eq (tasks : List Task) (id : String) :
    taskIndex tasks id = ((firstIndex id (tasks.map (·.id))).map fun k => (k, true)).getD (0, false) := by sorry

theorem taskIndex_of_ids {a b : List Task} (id : String) (h : a.map (·.id) = b.map (·.id)) :
    taskIndex a id = taskIndex b id := by sorry

theorem firstIndex_spec (id : String) : ∀ (ids : List String), id ∈ ids →
    ∃ k, firstIndex id ids = some k ∧ ids[k]? = some id
  := by sorry

theorem taskIndex_found {tasks : List Task} {id : String} (h : id ∈ tasks.map (·.id)) :
    (taskIndex tasks id).2 = true ∧ (taskIndex tasks id).1 < tasks.length ∧
      (tasks.getD (taskIndex tasks id).1 default).id = id := by sorry

theorem firstIndex_set_existing (id : String) : ∀ (ids : List String) (k : Nat),
    firstIndex id ids = some k → ids.set k id = ids
  := by sorry

theorem taskIndex_replace_first (tasks : List Task) (id : String) (t : Task) (ht : t.id = id) :
    (taskIndex (putTask tasks (taskIndex tasks id).1 t) id).1 = (taskIndex tasks id).1 := by sorry

theorem taskIndex_replace_absent_coverage :
    let tasks := [{ (default : Task) with id := "other" }]
    let replacement := { (default : Task) with id := "new" }
    (taskIndex tasks "new") = (0, false) ∧
      (taskIndex (putTask tasks (taskIndex tasks "new").1 replacement) "new") = (0, true) := by sorry

theorem getD_id_of_ids : ∀ {a b : List Task}, a.map (·.id) = b.map (·.id) → ∀ j,
    (a.getD j default).id = (b.getD j default).id
  := by sorry

theorem ids_set {a : List Task} {k : Nat} {u : Task} (h : u.id = (a.getD k default).id) :
    (a.set k u).map (·.id) = a.map (·.id) := by sorry

theorem getD_set_ne {α : Type} [Inhabited α] {a : List α} {i j : Nat} {u : α} (h : i ≠ j) :
    (a.set i u).getD j default = a.getD j default := by sorry

theorem getD_set_self {α : Type} [Inhabited α] {a : List α} {i : Nat} {u : α} (h : i < a.length) :
    (a.set i u).getD i default = u := by sorry

/-! ## Every failed input is a task of the state -/

theorem implementationInputs_mem (tasks : List Task) (t : Task) :
    ∀ x ∈ implementationInputs tasks t, x ∈ tasks.map (·.id) := by sorry

theorem failedInputs_mem (s : State) (t : Task) (place entry : Int64) :
    ∀ x ∈ failedInputs s t place entry, x ∈ attestedInputs s t place := by sorry

theorem failedInputs_found {s : State} {t : Task} {place entry : Int64} (himp : implements t = false) :
    ∀ x ∈ failedInputs s t place entry, x ∈ s.tasks.map (·.id) := by sorry

/-! ## What `enter` writes -/

theorem lastImplementation_line {a b : Task} (h : a.line = b.line) :
    lastImplementation a = lastImplementation b := by sorry

/-- `p` is `st` with at most the task at `k` replaced by one of `t`'s id, place and line, the same
applied keys and `movedAt`, and effects appended. -/
def WriteShape (st p : Stepping) (k : Nat) (t : Task) : Prop :=
  p.s.applied = st.s.applied ∧ p.s.movedAt = st.s.movedAt ∧
    (p.s.tasks = st.s.tasks ∨
      ∃ u, p.s.tasks = st.s.tasks.set k u ∧ u.id = t.id ∧ u.«at» = t.«at» ∧ u.line = t.line) ∧
    ∃ m, p.effects = st.effects ++ m

theorem WriteShape.refl (st : Stepping) (k : Nat) (t : Task) : WriteShape st st k t := by sorry

theorem WriteShape.put {st : Stepping} {k : Nat} {t u : Task} {s' : State} (a : Core.Time)
    (ht : s'.tasks = putTask st.s.tasks k u) (ha : s'.applied = st.s.applied) (hm : s'.movedAt = st.s.movedAt)
    (hid : u.id = t.id) (hat : u.«at» = t.«at») (hl : u.line = t.line) :
    WriteShape st { s := s', effects := st.effects, «at» := a } k t := by sorry

theorem WriteShape.upd {st q : Stepping} {k : Nat} {t : Task} {s' : State} (a : Core.Time)
    (h : WriteShape st q k t) (ht : s'.tasks = q.s.tasks) (ha : s'.applied = q.s.applied)
    (hm : s'.movedAt = q.s.movedAt) :
    WriteShape st { s := s', effects := q.effects, «at» := a } k t := by sorry

theorem WriteShape.replace {st q : Stepping} {k : Nat} {t u : Task} {s' : State} (a : Core.Time)
    (h : WriteShape st q k t) (ht : s'.tasks = putTask q.s.tasks k u)
    (ha : s'.applied = q.s.applied) (hm : s'.movedAt = q.s.movedAt)
    (hid : u.id = t.id) (hat : u.«at» = t.«at») (hl : u.line = t.line) :
    WriteShape st { s := s', effects := q.effects, «at» := a } k t := by sorry

theorem WriteShape.emit {st q : Stepping} {k : Nat} {t : Task} (e : Effect) (h : WriteShape st q k t) :
    WriteShape st (Workflow.emit q e).2 k t := by sorry

theorem WriteShape.tellEnded {st q : Stepping} {k : Nat} {t : Task} (e : Notice) (h : WriteShape st q k t) :
    WriteShape st (Workflow.tellEnded q e) k t := by sorry

theorem WriteShape.owe {st q : Stepping} {k : Nat} {t : Task} (kind : EffectKind) (o : Owe)
    (h : WriteShape st q k t) : WriteShape st (Workflow.owe q kind o) k t := by sorry

theorem WriteShape.mootOwed {st q : Stepping} {k : Nat} {t : Task} (m : Owed → Bool) (by_ : Core.Withdrawal)
    (h : WriteShape st q k t) : WriteShape st (Workflow.mootOwed q m by_) k t := by sorry

theorem WriteShape.updOn {st q : Stepping} {k : Nat} {t : Task} {s' : State} (a : Core.Time)
    (ht : s'.tasks = q.s.tasks) (ha : s'.applied = q.s.applied) (hm : s'.movedAt = q.s.movedAt)
    (h : WriteShape st q k t) :
    WriteShape st { s := s', effects := q.effects, «at» := a } k t := by sorry

theorem WriteShape.append {st q : Stepping} {k : Nat} {t : Task} {s' : State} (a : Core.Time) (m : List Effect)
    (h : WriteShape st q k t) (ht : s'.tasks = q.s.tasks) (ha : s'.applied = q.s.applied)
    (hm : s'.movedAt = q.s.movedAt) :
    WriteShape st { s := s', effects := q.effects ++ m, «at» := a } k t := by sorry

theorem WriteShape.forgetRunningAgent {st q : Stepping} {k : Nat} {t : Task} (task : String)
    (h : WriteShape st q k t) : WriteShape st (Workflow.forgetRunningAgent q task) k t := by sorry

theorem WriteShape.rememberRunningAgent {st q : Stepping} {k : Nat} {t : Task} (u : Task) (step : LineStep)
    (claim : String) (h : WriteShape st q k t) : WriteShape st (Workflow.rememberRunningAgent q u step claim) k t := by sorry

theorem WriteShape.rememberHeldRetroAgent {st q : Stepping} {k : Nat} {t : Task} (task : String)
    (h : WriteShape st q k t) : WriteShape st (Workflow.rememberHeldRetroAgent q task) k t := by sorry

theorem WriteShape.mootAgentTask {st q : Stepping} {k : Nat} {t : Task} (task : String) (by_ : Core.Withdrawal)
    (h : WriteShape st q k t) : WriteShape st (Workflow.mootAgentTask q task by_) k t := by sorry

open Lean Elab Tactic in
/-- Fails unless the goal is `WriteShape` of a `Stepping.mk` literal. `WriteShape.updOn` unifies with
any state through structure eta, and would rewrite a state that is not a literal into itself
forever. -/
elab "guard_literal_state" : tactic => do
  let goal := (← instantiateMVars (← getMainTarget)).consumeMData
  unless goal.isAppOfArity ``_root_.ProgressLine.Workflow.WriteShape 4 &&
      (goal.getArg! 1).isAppOfArity ``Workflow.Stepping.mk 3 do
    throwError "guard_literal_state: the state is not a `Stepping.mk` literal"

/-- Closes `WriteShape st p k t` where `p` is `base`'s state, or a record update or a task write of a
state it reaches, after emits, notices, owes and moots. Each rule matches its function by name: a
rule that unfolded the step's definitions to match would compare the state's sorted lists by
evaluation. A record update that keeps the tasks is tried before a task write, whose `rfl` would
unfold the updated state at default transparency. -/
macro "write_shape" base:term : tactic => `(tactic| repeat (first
  | with_reducible exact $base
  | with_reducible apply WriteShape.emit
  | with_reducible apply WriteShape.tellEnded
  | with_reducible apply WriteShape.owe
  | with_reducible apply WriteShape.mootOwed
  | with_reducible apply WriteShape.forgetRunningAgent
  | with_reducible apply WriteShape.rememberRunningAgent
  | with_reducible apply WriteShape.rememberHeldRetroAgent
  | with_reducible apply WriteShape.mootAgentTask
  | ((with_reducible apply WriteShape.put) <;> rfl)
  | (guard_literal_state; with_reducible refine WriteShape.updOn _ rfl rfl rfl ?_)
  | (refine WriteShape.replace _ ?_ rfl rfl rfl rfl rfl rfl)
  | (refine WriteShape.upd _ $base ?_ ?_ ?_ <;> rfl)))

theorem holdRetro_shape (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (ended : Notice) :
    WriteShape st (holdRetro st ti t hold ended) ti t := by sorry

theorem awaitChildren_shape (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice) :
    WriteShape st (awaitChildren st ti t mb c ended) ti t := by sorry

theorem holdsStart_shape (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice) :
    WriteShape st (holdsStart st t mb c ended).2 (taskIndex st.s.tasks t.id).1 t := by sorry

/-- What `enter st t` writes: at most the task at `taskIndex` of `t`'s id, which keeps `t`'s id,
place and line. -/
def EnterShape (st p : Stepping) (t : Task) : Prop :=
  WriteShape st p (taskIndex st.s.tasks t.id).1 t

theorem EnterShape.index {st p : Stepping} {t : Task} (h : EnterShape st p t) :
    (taskIndex p.s.tasks t.id).1 = (taskIndex st.s.tasks t.id).1 := by sorry

/-- Stated at `WriteShape`, not `EnterShape`, so `with_reducible apply` can try it on every branch of
`enter`: at `EnterShape` the match would unfold `takeMerge` against each branch that is not it. -/
theorem WriteShape.takeMerge {st q : Stepping} {t : Task}
    (h : WriteShape st q (taskIndex st.s.tasks t.id).1 t) (step : LineStep) (claim : String) (ended : Notice) :
    WriteShape st (Workflow.takeMerge q t step claim ended) (taskIndex st.s.tasks t.id).1 t := by sorry

theorem mootAgentTask_s_tasks (q : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask q task by_).s.tasks = q.s.tasks := by sorry

theorem WriteShape.waitAgent {st q : Stepping} {t : Task}
    (h : WriteShape st q (taskIndex st.s.tasks t.id).1 t) (step : LineStep) (start : Owe) (since : Core.Time) :
    WriteShape st (Workflow.waitAgent q t step start since) (taskIndex st.s.tasks t.id).1 t := by sorry

/-- `q` kept the task at `k` to `t`'s id, place and line, so does any state written from it. -/
theorem WriteShape.getD {st q : Stepping} {k : Nat} {t : Task} (h : WriteShape st q k t)
    (hput : (st.s.tasks.getD k default).id = t.id ∧ (st.s.tasks.getD k default).«at» = t.«at» ∧
      (st.s.tasks.getD k default).line = t.line) :
    (q.s.tasks.getD k default).id = t.id ∧ (q.s.tasks.getD k default).«at» = t.«at» ∧
      (q.s.tasks.getD k default).line = t.line := by sorry

theorem WriteShape.compose {st q p : Stepping} {k : Nat} {t u : Task} (h1 : WriteShape st q k t)
    (h2 : WriteShape q p k u) (hu : u.id = t.id ∧ u.«at» = t.«at» ∧ u.line = t.line) : WriteShape st p k t := by sorry

/-- `enter` holds the start, writing `t` at its index, or then enters the task it reloads from that index. -/
theorem enter_parts (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) :
    ∃ st' : Stepping, WriteShape st st' (taskIndex st.s.tasks t.id).1 t ∧
      (taskIndex st'.s.tasks t.id).1 = (taskIndex st.s.tasks t.id).1 ∧
      (WriteShape st (enter st t mb c reason ended) (taskIndex st.s.tasks t.id).1 t ∨
        WriteShape st' (enter st t mb c reason ended)
          (taskIndex st'.s.tasks (st'.s.tasks.getD (taskIndex st'.s.tasks t.id).1 default).id).1
          (st'.s.tasks.getD (taskIndex st'.s.tasks t.id).1 default)) := by sorry

/-- What `enter` keeps whatever the task at `t`'s index: the applied keys and `movedAt`, its effects appended. -/
theorem enter_append (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) :
    (enter st t mb c reason ended).s.applied = st.s.applied ∧ (enter st t mb c reason ended).s.movedAt = st.s.movedAt ∧
      ∃ m, (enter st t mb c reason ended).effects = st.effects ++ m := by sorry

/-- What `enter st t` writes, where the task at `t`'s index already has `t`'s id, place and line (each caller puts
`t` there first): at most that task, with them kept. -/
theorem enter_shape (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hput : (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).id = t.id ∧
      (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).«at» = t.«at» ∧
      (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).line = t.line) :
    EnterShape st (enter st t mb c reason ended) t := by sorry

/-! ## `enter` keeps whether the plan attests -/

theorem emit_attests (q : Stepping) (e : Effect) : (emit q e).2.s.attests = q.s.attests := by sorry

theorem owe_attests (q : Stepping) (kind : EffectKind) (o : Owe) : (owe q kind o).s.attests = q.s.attests := by sorry

theorem tellEnded_attests (q : Stepping) (ended : Notice) : (tellEnded q ended).s.attests = q.s.attests := by sorry

theorem mootOwed_attests (q : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed q m by_).s.attests = q.s.attests := by sorry

theorem takeMerge_attests (q : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    (takeMerge q t step claim ended).s.attests = q.s.attests := by sorry

theorem holdsStart_attests (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice) :
    (holdsStart st t mb c ended).2.s.attests = st.s.attests := by sorry

theorem forgetRunningAgent_attests (q : Stepping) (task : String) :
    (forgetRunningAgent q task).s.attests = q.s.attests := by sorry

theorem rememberRunningAgent_attests (q : Stepping) (u : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent q u step claim).s.attests = q.s.attests := by sorry

theorem rememberHeldRetroAgent_attests (q : Stepping) (task : String) :
    (rememberHeldRetroAgent q task).s.attests = q.s.attests := by sorry

theorem mootAgentTask_attests (q : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask q task by_).s.attests = q.s.attests := by sorry

theorem waitAgent_attests (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    (waitAgent q t step start since).s.attests = q.s.attests := by sorry

set_option backward.split false in
theorem enterReady_attests (q : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (fromAgent : Bool) (failed : FailedInput) :
    (enterReady q t step claim mb c reason n fromAgent failed).s.attests = q.s.attests := by sorry

set_option backward.split false in
theorem enter_attests (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    (enter st t mb c reason n).s.attests = st.s.attests := by sorry

/-! ## One pass of the loop that returns the failed inputs -/

theorem waitAttestation_shape (st : Stepping) (ti : Nat) (hi : ti < st.s.tasks.length) :
    (waitAttestation st ti).s.applied = st.s.applied ∧ (waitAttestation st ti).s.movedAt = st.s.movedAt ∧
    (∃ l, (waitAttestation st ti).effects = st.effects ++ l) ∧
    (waitAttestation st ti).s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    ((waitAttestation st ti).s.tasks.getD ti default).wait = WaitAttestation ∧
    ((waitAttestation st ti).s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» ∧
    ∀ j, j ≠ ti → (waitAttestation st ti).s.tasks.getD j default = st.s.tasks.getD j default := by sorry

/-- What one pass that returns the failed input `id` writes: the task at `k` becomes one of `id`'s
id, at the last implementing place of the task that stood there, on the same line. -/
def ReturnStep (q r : Stepping) (k : Nat) (id : String) : Prop :=
  r.s.applied = q.s.applied ∧ r.s.movedAt = q.s.movedAt ∧ (∃ m, r.effects = q.effects ++ m) ∧
    ∃ w, r.s.tasks = q.s.tasks.set k w ∧ w.id = id ∧
      w.«at» = lastImplementation (q.s.tasks.getD k default) ∧ w.line = (q.s.tasks.getD k default).line

theorem ReturnStep.keep {q r : Stepping} {k j : Nat} {id : String}
    (h : ReturnStep q r k id) (hne : k ≠ j) :
    r.s.tasks.getD j default = q.s.tasks.getD j default := by sorry

theorem ReturnStep.emits {q X : Stepping} {k : Nat} {id : String} (l : List Effect) (h : ReturnStep q X k id) :
    ReturnStep q (Id.run (forIn l X fun e p => pure (ForInStep.yield (emit p e).2))) k id := by sorry

private theorem return_left_shape (st : Stepping) (t : Task) (d : Int64) :
    ∃ ow L m, leftFrom st t d =
      { st with s := { st.s with owed := ow, lastEffect := L }, effects := st.effects ++ m } := by sorry

/-- A return after leaving also returns from the preceding state, including the appended effects. -/
theorem ReturnStep.of_left {q r : Stepping} {k : Nat} {id : String} {ow : List Owed} {L : Core.EffectID}
    {m : List Effect}
    (h : ReturnStep { q with s := { q.s with owed := ow, lastEffect := L }, effects := q.effects ++ m } r k id) :
    ReturnStep q r k id := by sorry

theorem returnStep_shape {q : Stepping} {id : String} (hfound : id ∈ q.s.tasks.map (·.id)) (input : Task)
    (c : Handoff) (why : FailedInput)
    (hid : input.id = (q.s.tasks.getD (taskIndex q.s.tasks id).1 default).id)
    (hat : input.«at» = lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default))
    (hl : input.line = (q.s.tasks.getD (taskIndex q.s.tasks id).1 default).line) :
    let p := enter { q with s.tasks := putTask q.s.tasks (taskIndex q.s.tasks id).1 input } input true c "" default
    let X : Stepping := { p with effects := oweFailedFrom p.effects q.effects.length id why }
    ReturnStep q (markAgentWait X q.effects.length id why) (taskIndex q.s.tasks id).1 id := by sorry

/-! ## The return -/

/-- What the loop keeps from its start `ts`: the applied keys, `movedAt`, the ids, every task whose
id is none of `L`, and the effects so far. -/
def ReturnShape (st : Stepping) (ts : List Task) (L : List String) (q : Stepping) : Prop :=
  q.s.applied = st.s.applied ∧ q.s.movedAt = st.s.movedAt ∧ q.s.tasks.map (·.id) = ts.map (·.id) ∧
    (∀ j, (∀ id ∈ L, (ts.getD j default).id ≠ id) → q.s.tasks.getD j default = ts.getD j default) ∧
    ∃ m, q.effects = st.effects ++ m

theorem returnShape_step {st q r : Stepping} {ts : List Task} {L : List String} {id : String}
    (hq : ReturnShape st ts L q) (hL : id ∈ L) (hf : id ∈ ts.map (·.id))
    (hr : ReturnStep q r (taskIndex q.s.tasks id).1 id) : ReturnShape st ts L r := by sorry

/-- The loop starts where the tells leave the state: they write no task. -/
theorem returnTells_shape (st : Stepping) (ti : Nat) (t : Task) (l L : List String) (hi : ti < st.s.tasks.length) :
    ReturnShape st (waitAttestation st ti).s.tasks L (Id.run (forIn l (waitAttestation st ti) fun id p =>
      pure (ForInStep.yield (tellInputHead p id
        (evidenceOf p.s.evidence id t.id t.«at»).1.sourceHead "failed"
        (evidenceOf p.s.evidence id t.id t.«at»).1.readHead)))) := by sorry

theorem returns_of_shape {st q : Stepping} {ti : Nat} {L : List String} (hi : ti < st.s.tasks.length)
    (hti : q.s.tasks.getD ti default = (waitAttestation st ti).s.tasks.getD ti default)
    (h : ReturnShape st (waitAttestation st ti).s.tasks L q) :
    q.s.applied = st.s.applied ∧ q.s.movedAt = st.s.movedAt ∧ q.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    (q.s.tasks.getD ti default).wait = WaitAttestation ∧
    (q.s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» ∧
    (∀ j, j ≠ ti → (∀ id ∈ L, (st.s.tasks.getD j default).id ≠ id) →
      q.s.tasks.getD j default = st.s.tasks.getD j default) ∧
    ∃ m, q.effects = st.effects ++ m := by sorry

/-- The two guards `returnAttested` passes on a non-implementing task whose step attests inputs, one
of which failed. -/
theorem returnAttested_guards {st : Stepping} {ti : Nat} (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
      (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry ≠ []) :
    (!st.s.attests || implements (st.s.tasks.getD ti default) ||
      (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = false ∧
    ((failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
      (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry).length == 0) =
      false := by sorry

theorem returnShape_keep {st q r : Stepping} {ts : List Task} {L : List String} {id : String} {ti : Nat}
    {T : Task} (hq : ReturnShape st ts L q ∧ q.s.tasks.getD ti default = T) (hL : id ∈ L)
    (hf : id ∈ ts.map (·.id)) (hne : (taskIndex q.s.tasks id).1 ≠ ti)
    (hr : ReturnStep q r (taskIndex q.s.tasks id).1 id) : ReturnShape st ts L r ∧ r.s.tasks.getD ti default = T := by sorry

abbrev failedFor (st : Stepping) (ti : Nat) : List String :=
  let t := st.s.tasks.getD ti default
  failedInputs st.s t t.«at» (entryRun st.s.runs t.id t.«at» (stepAt t t.«at»).1.role).1.entry

/-- The failed inputs of the task at `ti` whose failed head the tasks that need them are told: each failed input whose
work is not on main (`onMain`), as `returnAttested` reads it after the task waits for attestation (main's
`returnable`, `workflow/attestation.go:427-436` at cybermonklabs/legion#9982's 22fa0ba1). -/
abbrev toldFor (st : Stepping) (ti : Nat) : List String :=
  (failedFor st ti).filter fun id => !onMain (taskOf (waitAttestation st ti).s.tasks id).1

def failedTells (st : Stepping) (t : Task) (l : List String) : Stepping :=
  Id.run (forIn l st fun id p => pure (ForInStep.yield (tellInputHead p id
    (evidenceOf p.s.evidence id t.id t.«at»).1.sourceHead "failed"
    (evidenceOf p.s.evidence id t.id t.«at»).1.readHead)))

/-- The failed input `id` moved back to its last implementing place. -/
def returnedInput (s : State) (id : String) : Task :=
  let input := s.tasks.getD (taskIndex s.tasks id).1 default
  { input with «at» := lastImplementation input, state := TaskRunning, wait := "", pass := input.pass + 1 }

def returnWhy (s : State) (t : Task) (row : Row) (id : String) : FailedInput :=
  { task := t.id, place := t.«at», input := id,
    head := (s.tasks.getD (taskIndex s.tasks id).1 default).passedHead,
    reviewHead := row.decision.head, reviewBody := row.decision.body }

/-- One pass of `returnInputs`' loop for the failed input `id`: an input that is not revocable (its steps did not
pass, or its work is on main by its own pull request) or has no implementing place stays; else it returns as
`returnInput` returns it. -/
def returnInputStep (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String) : Stepping :=
  let input := st.s.tasks.getD (taskIndex st.s.tasks id).1 default
  if !revocable input || lastImplementation input == 0 then st
  else
    let q := leftFrom st input (lastImplementation input)
    let moved := returnedInput st.s id
    let p := enter { q with s.tasks := putTask q.s.tasks (taskIndex st.s.tasks id).1 moved } moved true
      carried "" default
    markAgentWait { p with effects := oweFailedFrom p.effects q.effects.length id (returnWhy st.s t row id) }
      q.effects.length id (returnWhy st.s t row id)

def returnInputTrace (st : Stepping) (t : Task) (row : Row) (carried : Handoff) :
    List String → List (String × List Effect × List Effect) × Stepping
  | [] => ([], st)
  | id :: ids =>
    let next := returnInputStep st t row carried id
    let rest := returnInputTrace next t row carried ids
    ((id, st.effects, next.effects) :: rest.1, rest.2)

theorem returnInputTrace_inputs (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (ids : List String) :
    ((returnInputTrace st t row carried ids).1.map Prod.fst) = ids := by sorry

theorem returnInputTrace_loop (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (ids : List String) :
    (returnInputTrace st t row carried ids).2 =
      Id.run (forIn ids st fun id p =>
        pure (ForInStep.yield (returnInputStep p t row carried id))) := by sorry

/-- Each input's effects before its pass are the previous input's after, from the first state's to
the last's. -/
theorem returnInputTrace_chain (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (ids : List String) :
    (returnInputTrace st t row carried ids).1.map (·.2.1) ++
        [(returnInputTrace st t row carried ids).2.effects] =
      st.effects :: (returnInputTrace st t row carried ids).1.map (·.2.2) := by sorry

theorem returnInputStep_skipped (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String)
    (h : (!revocable (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ||
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) == 0) = true) :
    returnInputStep st t row carried id = st := by sorry

theorem returnInputStep_moved (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String)
    (h : (!revocable (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ||
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) == 0) = false) :
    returnInputStep st t row carried id =
      let q := leftFrom st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default)
        (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default))
      let moved := returnedInput st.s id
      let p := enter { q with s.tasks := putTask q.s.tasks (taskIndex st.s.tasks id).1 moved } moved true
        carried "" default
      markAgentWait { p with effects := oweFailedFrom p.effects q.effects.length id (returnWhy st.s t row id) }
        q.effects.length id (returnWhy st.s t row id) := by sorry

theorem forIn_congr_body {α β : Type} (l : List α) (init : β) {f g : α → β → Id (ForInStep β)}
    (h : ∀ a b, f a b = g a b) : forIn l init f = forIn l init g := by sorry

/-- The copy's `returnInput` of a revocable input is `returnInputStep`'s return of it. -/
theorem returnInput_returnInputStep (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String)
    (h : (!revocable (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ||
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) == 0) = false) :
    returnInput st id (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default))
        (returnWhy st.s t row id) carried =
      returnInputStep st t row carried id := by sorry

/-- The return of `id` withdraws its old place, enters the moved task, marks its failure, then searches
for its start. The settle's last pass (`returnLacking`) returns each task so. -/
def returnMoved (st : Stepping) (id : String) (why : FailedInput) : Stepping :=
  let q := leftFrom st (st.s.tasks.getD (taskIndex st.s.tasks id).1 default)
    (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default))
  let moved := returnedInput st.s id
  let p := enter { q with s.tasks := putTask q.s.tasks (taskIndex st.s.tasks id).1 moved } moved true default ""
    default
  markAgentWait { p with effects := oweFailedFrom p.effects q.effects.length id why } q.effects.length id why

theorem returnInput_moved (st : Stepping) (id : String) (why : FailedInput) :
    returnInput st id (lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default)) why default =
      returnMoved st id why := by sorry

/-- The task `returnLacking`'s pass over `t` reads in the stepping `p`: the one of `t`'s id. -/
abbrev lackingTask (p : Stepping) (t : Task) : Task := p.s.tasks.getD (taskIndex p.s.tasks t.id).1 default

/-- One pass of `returnLacking`'s loop: the task `t` returned by `returnMoved` where the pass returns it and it has an
implementing place; else rejoined by `rejoinAttester` where the pass rejoins it (LEGION's decision of 2026-12-17
08:05Z). -/
def lackingStep (s0 : State) (t : Task) (p : Stepping) : Stepping :=
  if (returnsLacking s0 t && lastImplementation (lackingTask p t) != 0) = true then
    returnMoved p t.id (lackingWhy s0 t (lackingTask p t))
  else if rejoinsUnread s0 t = true then rejoinAttester p (taskIndex p.s.tasks t.id).1
  else p

theorem returnLacking_eq (st : Stepping) :
    returnLacking st = if (!st.s.attests || st.s.lingers) = true then st
      else Id.run (forIn st.s.tasks st fun t p => pure (ForInStep.yield (lackingStep st.s t p))) := by sorry

/-- The return of the failed inputs, where some input failed, is their returns in turn after the tells of the inputs
not on main (`toldFor`). -/
theorem returnAttested_input_trace (st : Stepping) (ti : Nat) (carried : Handoff)
    (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedFor st ti ≠ []) :
    let t := st.s.tasks.getD ti default
    let row := rowAt st.s.rows t.id t.«at» (stepAt t t.«at»).1.role
    let first := failedTells (waitAttestation st ti) t (toldFor st ti)
    (returnAttested st ti carried).2 =
      (returnInputTrace first t row carried (failedFor st ti)).2 := by sorry

private theorem returnedInput_keeps (s : State) (id : String) :
    (returnedInput s id).id = (s.tasks.getD (taskIndex s.tasks id).1 default).id ∧
      (returnedInput s id).«at» = lastImplementation (s.tasks.getD (taskIndex s.tasks id).1 default) ∧
      (returnedInput s id).line = (s.tasks.getD (taskIndex s.tasks id).1 default).line := by sorry

/-- The return's proofs reason about `returnInputStep`, not `returnAttested`'s unfolded loop body:
unifying `returnStep_shape` with that body unfolds `oweFailedFrom` and `enter`, about a minute a use. -/
private theorem returnInputStep_returnStep {q : Stepping} {id : String} (hfound : id ∈ q.s.tasks.map (·.id))
    (t : Task) (row : Row) (carried : Handoff)
    (hmove : (!revocable (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) ||
      lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks id).1 default) == 0) = false) :
    ReturnStep q (returnInputStep q t row carried id) (taskIndex q.s.tasks id).1 id := by sorry

private theorem forIn_yield_invariant {α β : Type} (l : List α) (init : β) (g : α → β → β) (P : β → Prop)
    (h0 : P init) (hs : ∀ a ∈ l, ∀ b, P b → P (g a b)) :
    P (Id.run (forIn l init fun a b => pure (ForInStep.yield (g a b)))) := by sorry

/-- A task that implements nothing has no implementing place: `lastImplementation` answers 0. -/
theorem lastImplementation_of_implements {t : Task} (h : implements t = false) : lastImplementation t = 0 := by sorry

/-- `waitAttestation` keeps the line of the task it holds. -/
theorem waitAttestation_line (st : Stepping) (ti : Nat) (hi : ti < st.s.tasks.length) :
    ((waitAttestation st ti).s.tasks.getD ti default).line = (st.s.tasks.getD ti default).line := by sorry

theorem returnAttested_returns (st : Stepping) (ti : Nat) (c : Handoff)
    (hi : ti < st.s.tasks.length) (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
      (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry ≠ [])
    :
    let p := returnAttested st ti c
    p.1 = true ∧ p.2.s.applied = st.s.applied ∧ p.2.s.movedAt = st.s.movedAt ∧
    p.2.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    (p.2.s.tasks.getD ti default).wait = WaitAttestation ∧
    (p.2.s.tasks.getD ti default).«at» = (st.s.tasks.getD ti default).«at» ∧
    (∀ j, j ≠ ti → (∀ id ∈ failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
        (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry,
        (st.s.tasks.getD j default).id ≠ id) →
      p.2.s.tasks.getD j default = st.s.tasks.getD j default) ∧
    ∃ m, p.2.effects = st.effects ++ m := by sorry

/-! ## Where each failed input goes -/

/-- `forIn_invariant_mem` for a loop whose every pass goes on, where the invariant may read the
elements already passed. -/
theorem forIn_yield_mem {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : List α → β → Prop) (h0 : P [] init)
    (hs : ∀ done a b, a ∈ l → P done b → ∃ b', f a b = ForInStep.yield b' ∧ P (done ++ [a]) b') :
    P l (forIn l init f) := by sorry

/-- `ReturnShape`, and where the task of the failed input `id0` stands: as it started, `T0`, until
the loop passes `id0`, and from then on at `T0`'s last implementing place on `T0`'s line. -/
def PlaceShape (st : Stepping) (ts : List Task) (L : List String) (id0 : String) (T0 : Task)
    (done : List String) (q : Stepping) : Prop :=
  ReturnShape st ts L q ∧
    (id0 ∈ done → (q.s.tasks.getD (taskIndex ts id0).1 default).«at» = lastImplementation T0 ∧
      (q.s.tasks.getD (taskIndex ts id0).1 default).line = T0.line) ∧
    (id0 ∉ done → q.s.tasks.getD (taskIndex ts id0).1 default = T0)

theorem placeShape_skip {st q : Stepping} {ts : List Task} {L done : List String} {id0 a : String} {T0 : Task}
    (hq : PlaceShape st ts L id0 T0 done q) (hT0 : revocable T0 = true) (hT0' : lastImplementation T0 ≠ 0)
    (hc : (!revocable (q.s.tasks.getD (taskIndex q.s.tasks a).1 default) ||
      lastImplementation (q.s.tasks.getD (taskIndex q.s.tasks a).1 default) == 0) = true) :
    PlaceShape st ts L id0 T0 (done ++ [a]) q := by sorry

theorem placeShape_step {st q r : Stepping} {ts : List Task} {L done : List String} {id0 a : String} {T0 : Task}
    (hq : PlaceShape st ts L id0 T0 done q) (hL : a ∈ L) (hf : a ∈ ts.map (·.id)) (hf0 : id0 ∈ ts.map (·.id))
    (hr : ReturnStep q r (taskIndex q.s.tasks a).1 a) : PlaceShape st ts L id0 T0 (done ++ [a]) r := by sorry

/-- Each failed input that is revocable and has an implementing step goes back to its last implementing place,
wherever some input failed. -/
theorem returnAttested_places (st : Stepping) (ti : Nat) (c : Handoff)
    (hi : ti < st.s.tasks.length) (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
      (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry ≠ [])
    :
    ∀ id ∈ failedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
      (entryRun st.s.runs (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role).1.entry,
      revocable (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) = true →
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ≠ 0 →
      ((returnAttested st ti c).2.s.tasks.getD (taskIndex st.s.tasks id).1 default).«at» =
        lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) := by sorry

/-! ## Effects emitted by a return -/

def failedTellSegments (st : Stepping) (t : Task) : List String → List (String × List Effect)
  | [] => []
  | id :: ids =>
    let next := tellInputHead st id (evidenceOf st.s.evidence id t.id t.«at»).1.sourceHead "failed"
      (evidenceOf st.s.evidence id t.id t.«at»).1.readHead
    (id, next.effects.drop st.effects.length) :: failedTellSegments next t ids

theorem failedTellSegments_inputs (st : Stepping) (t : Task) (ids : List String) :
    (failedTellSegments st t ids).map Prod.fst = ids := by sorry

theorem failedTells_cons (st : Stepping) (t : Task) (id : String) (ids : List String) :
    failedTells st t (id :: ids) =
      failedTells (tellInputHead st id (evidenceOf st.s.evidence id t.id t.«at»).1.sourceHead "failed"
        (evidenceOf st.s.evidence id t.id t.«at»).1.readHead) t ids := by sorry

theorem failedTellSegments_effects (st : Stepping) (t : Task) (ids : List String) :
    (failedTells st t ids).effects =
      st.effects ++ (failedTellSegments st t ids).flatMap Prod.snd := by sorry

/-- What `waitAttestation` keeps of the state, and the effects it adds: the moots of the starts it withdraws. -/
theorem waitAttestation_fields (st : Stepping) (ti : Nat) :
    (waitAttestation st ti).s.issue = st.s.issue ∧ (waitAttestation st ti).s.evidence = st.s.evidence ∧
    ∃ moots, (waitAttestation st ti).effects = st.effects ++ moots ∧ ∀ f ∈ moots, f.kind = EffectMoot := by sorry

/-- The effects a failed attestation's return adds, in order: the moots of the attester's starts its wait withdraws,
the tells of the failed heads of the inputs not on main (`toldFor`), then the rest: no tell names an input whose work
is on main (main's `returnable`, `workflow/attestation.go:427-436` at cybermonklabs/legion#9982's 22fa0ba1). -/
theorem input_tells_prefix (st : Stepping) (ti : Nat) (c : Handoff)
    (hi : ti < st.s.tasks.length) (ha : st.s.attests = true)
    (himp : implements (st.s.tasks.getD ti default) = false)
    (hin : attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» ≠ [])
    (hf : failedFor st ti ≠ []) :
    ∃ moots inputTells rest,
      (returnAttested st ti c).2.effects = st.effects ++ moots ++ inputTells ++ rest ∧
      (∀ f ∈ moots, f.kind = EffectMoot) ∧
      inputTells = (failedTellSegments (waitAttestation st ti) (st.s.tasks.getD ti default)
        (toldFor st ti)).flatMap Prod.snd ∧
      ∀ f ∈ inputTells, f.kind = EffectTell ∧ ∃ id ∈ toldFor st ti,
        f.tell.why = inputHeadWords id st.s.issue "failed"
          (evidenceOf st.s.evidence id (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»).1.readHead
          (evidenceOf st.s.evidence id (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»).1.sourceHead
          f.tell.task := by sorry

theorem oweFailedFrom_shape (effects : List Effect) (from_ : Nat) (id : String) (why : FailedInput) :
    oweFailedFrom effects from_ id why = effects ∨
      ∃ i, from_ ≤ i ∧ oweFailedFrom effects from_ id why =
        effects.set i { effects.getD i default with owe.failed := why } := by sorry

theorem oweFailedFrom_account (effects : List Effect) (from_ : Nat) (id : String) (why : FailedInput) :
    oweFailedFrom effects from_ id why = effects ∨
      ∃ i, from_ ≤ i ∧
        (∀ j, j ≠ i →
          (oweFailedFrom effects from_ id why).getD j default = effects.getD j default) ∧
        (i < effects.length →
          (oweFailedFrom effects from_ id why).getD i default =
            { effects.getD i default with owe.failed := why }) := by sorry

def returnedOwe (id : String) : Effect :=
  { (default : Effect) with kind := EffectOweTask, owe := { (default : Owe) with task := id } }

/-- The effect at `i`, at or after `from_`, owes `id`'s start: an `owe_task`, or an `await_agent` that keeps it
until its agent is free. -/
def OweAt (effects : List Effect) (from_ : Nat) (id : String) (i : Nat) : Prop :=
  from_ ≤ i ∧ ∃ e, effects[i]? = some e ∧ (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) ∧ e.owe.task = id

/-- Only the last start of `id` owed at or after `from_` receives the failure; if there is none,
the effects are unchanged. -/
def FailureMark (before after : List Effect) (from_ : Nat) (id : String) (why : FailedInput) : Prop :=
  ((∀ i, ¬ OweAt before from_ id i) → after = before) ∧
  (∀ i e, from_ ≤ i → before[i]? = some e → (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) →
    e.owe.task = id →
    (∀ j, i < j → ¬ OweAt before from_ id j) →
    after = before.set i { e with owe.failed := why })

def LastReturnedOwe (f : List Effect → Nat → String → FailedInput → List Effect) : Prop :=
  ∀ effects from_ id why, FailureMark effects (f effects from_ id why) from_ id why

theorem OweAt.lt {effects : List Effect} {from_ : Nat} {id : String} {i : Nat}
    (h : OweAt effects from_ id i) : i < effects.length := by sorry

theorem oweAt_append_lt {done : List Effect} {e : Effect} {from_ : Nat} {id : String} {i : Nat}
    (hi : i < done.length) : OweAt (done ++ [e]) from_ id i ↔ OweAt done from_ id i := by sorry

theorem oweAt_append_self {done : List Effect} {e : Effect} {from_ : Nat} {id : String} :
    OweAt (done ++ [e]) from_ id done.length ↔
      from_ ≤ done.length ∧ (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) ∧ e.owe.task = id := by sorry

theorem oweAt_append_cases {done : List Effect} {e : Effect} {from_ : Nat} {id : String} {i : Nat}
    (h : OweAt (done ++ [e]) from_ id i) :
    (i < done.length ∧ OweAt done from_ id i) ∨
      (i = done.length ∧ from_ ≤ done.length ∧ (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) ∧
        e.owe.task = id) := by sorry

/-- What the loop of `oweFailedFrom` holds after the effects `done`: its index counts them, and what it
found is the last start of `id` owed at or after `from_` among them, if there is one. -/
def OweSearch (done : List Effect) (from_ : Nat) (id : String) (q : Option Nat × Nat) : Prop :=
  q.2 = done.length ∧ (q.1 = none → ∀ i, ¬ OweAt done from_ id i) ∧
    ∀ a, q.1 = some a → OweAt done from_ id a ∧ ∀ j, a < j → ¬ OweAt done from_ id j

theorem oweSearch_hit {done : List Effect} {e : Effect} {from_ : Nat} {id : String} {q : Option Nat × Nat}
    (hq : OweSearch done from_ id q)
    (hc : (decide (q.2 ≥ from_) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id) =
      true) :
    OweSearch (done ++ [e]) from_ id (some q.2, q.2 + 1) := by sorry

theorem oweSearch_miss {done : List Effect} {e : Effect} {from_ : Nat} {id : String} {q : Option Nat × Nat}
    (hq : OweSearch done from_ id q)
    (hc : ¬ (decide (q.2 ≥ from_) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id) =
      true) :
    OweSearch (done ++ [e]) from_ id (q.1, q.2 + 1) := by sorry

theorem oweFailedFrom_search (effects : List Effect) (from_ : Nat) (id : String) :
    OweSearch effects from_ id (Id.run (forIn effects ((none : Option Nat), 0) fun e __s =>
      if (decide (__s.2 ≥ from_) && (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id) =
          true then
        pure (ForInStep.yield (some __s.2, __s.2 + 1))
      else pure (ForInStep.yield (__s.1, __s.2 + 1))) : Option Nat × Nat) := by sorry

theorem oweFailedFrom_none (effects : List Effect) (from_ : Nat) (id : String) (why : FailedInput)
    (hno : ∀ i, ¬ OweAt effects from_ id i) : oweFailedFrom effects from_ id why = effects := by sorry

theorem oweFailedFrom_last (effects : List Effect) (from_ : Nat) (id : String) (why : FailedInput) {i : Nat}
    (hi : OweAt effects from_ id i) (hlast : ∀ j, i < j → ¬ OweAt effects from_ id j) :
    oweFailedFrom effects from_ id why = effects.set i { effects.getD i default with owe.failed := why } := by sorry

theorem oweFailedFrom_last_returned_owe : LastReturnedOwe oweFailedFrom := by sorry

theorem emits_effects (l : List Effect) (X : Stepping) :
    ∃ tells, (Id.run (forIn l X fun e q => pure (ForInStep.yield (emit q e).2)) : Stepping).effects =
      X.effects ++ tells ∧ tells.map Effect.kind = l.map Effect.kind := by sorry

/-- The returned input's entry effects after the withdrawal of its old place, with failure details
written from where the entry starts. -/
theorem returnInputStep_effects (p : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String)
    (hmove : (!revocable (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ||
      lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) == 0) = false) :
    let q := leftFrom p (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)
      (lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default))
    ∃ entered marked,
      (enter { q with s.tasks := putTask q.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) }
        (returnedInput p.s id) true carried "" default).effects = q.effects ++ entered ∧
      FailureMark (q.effects ++ entered) marked q.effects.length id (returnWhy p.s t row id) ∧
      (returnInputStep p t row carried id).effects = marked := by sorry

theorem tellInputHead_no_waiters (st : Stepping) (input source verdict head : String)
    (h : tasksWaitingOn st.s.tasks input = []) :
    tellInputHead st input source verdict head = st := by sorry

theorem tellInputHead_single_ineligible (st : Stepping) (input source verdict head id : String)
    (hw : tasksWaitingOn st.s.tasks input = [id])
    (bad : (!implements (taskOf st.s.tasks id).1 || (taskOf st.s.tasks id).1.«at» == 0 ||
      !((taskOf st.s.tasks id).1.state == TaskRunning || (taskOf st.s.tasks id).1.state == TaskPassed)) = true) :
    tellInputHead st input source verdict head = st := by sorry

theorem tellInputHead_single_no_run (st : Stepping) (input source verdict head id : String)
    (hw : tasksWaitingOn st.s.tasks input = [id])
    (valid : (!implements (taskOf st.s.tasks id).1 || (taskOf st.s.tasks id).1.«at» == 0 ||
      !((taskOf st.s.tasks id).1.state == TaskRunning || (taskOf st.s.tasks id).1.state == TaskPassed)) = false)
    (hrun : (inputHeadRecipient st.s.runs (taskOf st.s.tasks id).1
      (if (taskOf st.s.tasks id).1.state == TaskPassed ||
          (taskOf st.s.tasks id).1.wait == WaitAttestation then
        lastImplementation (taskOf st.s.tasks id).1 else (taskOf st.s.tasks id).1.«at»)).2 = false) :
    tellInputHead st input source verdict head = st := by sorry

theorem tellInputHead_single_already_told (st : Stepping) (input source verdict head id : String)
    (hw : tasksWaitingOn st.s.tasks input = [id])
    (valid : (!implements (taskOf st.s.tasks id).1 || (taskOf st.s.tasks id).1.«at» == 0 ||
      !((taskOf st.s.tasks id).1.state == TaskRunning || (taskOf st.s.tasks id).1.state == TaskPassed)) = false)
    (hrun : (inputHeadRecipient st.s.runs (taskOf st.s.tasks id).1
      (if (taskOf st.s.tasks id).1.state == TaskPassed ||
          (taskOf st.s.tasks id).1.wait == WaitAttestation then
        lastImplementation (taskOf st.s.tasks id).1 else (taskOf st.s.tasks id).1.«at»)).2 = true)
    (told : st.s.told.contains {
      kind := ToldInputHead
      key := s!"{st.s.issue}:{st.s.generation}:{id}:{input}:{source}:{verdict}:{head}" } = true) :
    tellInputHead st input source verdict head = st := by sorry

theorem tellInputHead_single_eligible (st : Stepping) (input source verdict head id : String)
    (hw : tasksWaitingOn st.s.tasks input = [id])
    (valid : (!implements (taskOf st.s.tasks id).1 || (taskOf st.s.tasks id).1.«at» == 0 ||
      !((taskOf st.s.tasks id).1.state == TaskRunning || (taskOf st.s.tasks id).1.state == TaskPassed)) = false)
    (hrun : (inputHeadRecipient st.s.runs (taskOf st.s.tasks id).1
      (if (taskOf st.s.tasks id).1.state == TaskPassed ||
          (taskOf st.s.tasks id).1.wait == WaitAttestation then
        lastImplementation (taskOf st.s.tasks id).1 else (taskOf st.s.tasks id).1.«at»)).2 = true)
    (fresh : st.s.told.contains {
      kind := ToldInputHead
      key := s!"{st.s.issue}:{st.s.generation}:{id}:{input}:{source}:{verdict}:{head}" } = false) :
    let t := (taskOf st.s.tasks id).1
    let place := if t.state == TaskPassed || t.wait == WaitAttestation then lastImplementation t else t.«at»
    let recipient := (inputHeadRecipient st.s.runs t place).1
    let told : Told := {
      kind := ToldInputHead
      key := s!"{st.s.issue}:{st.s.generation}:{id}:{input}:{source}:{verdict}:{head}" }
    tellInputHead st input source verdict head =
      (emit { st with s.told := putTold st.s.told told }
        { (default : Effect) with
          kind := EffectTell
          tell := { claim := recipient.claim, role := recipient.role, task := id,
                    why := inputHeadWords input st.s.issue verdict head source id } }).2 := by sorry

/-! ## Coverage: the hypotheses hold together, and the return moves an input -/

/-- An attesting plan: `b` attests the implementation of `a`, which passed at its second step, and
`b`'s attestation of `a` failed. -/
def returnExample : Stepping :=
  { s := { (default : State) with
      attests := true,
      tasks := [{ (default : Task) with
                  id := "a", «at» := 2, state := TaskPassed,
                  line := [{ (default : LineStep) with role := Implementer, implements := true },
                           { (default : LineStep) with role := "tester" }] },
                { (default : Task) with
                  id := "b", «at» := 1, state := TaskRunning, needs := ["a"],
                  line := [{ (default : LineStep) with role := "auditor", attests := true }] }],
      evidence := [{ (default : Attestation) with
                     task := "a", attester := "b", position := 1, verdict := VerdictFail }] },
    effects := [], «at» := 0 }

/-- Without this instance the hypotheses of `returnAttested_returns` and `returnAttested_places`
could contradict one another, and both would hold of every return. -/
theorem returnAttested_coverage :
    1 < returnExample.s.tasks.length ∧ returnExample.s.attests = true ∧
    implements (returnExample.s.tasks.getD 1 default) = false ∧
    (returnExample.s.tasks.getD 1 default).state ≠ TaskPassed ∧
    attestedInputs returnExample.s (returnExample.s.tasks.getD 1 default)
      (returnExample.s.tasks.getD 1 default).«at» ≠ [] ∧
    failedInputs returnExample.s (returnExample.s.tasks.getD 1 default) (returnExample.s.tasks.getD 1 default).«at»
      (entryRun returnExample.s.runs (returnExample.s.tasks.getD 1 default).id
        (returnExample.s.tasks.getD 1 default).«at»
        (stepAt (returnExample.s.tasks.getD 1 default) (returnExample.s.tasks.getD 1 default).«at»).1.role).1.entry =
      ["a"] ∧
    revocable (returnExample.s.tasks.getD 0 default) = true ∧
    (returnExample.s.tasks.getD 1 default).id ≠ "a" ∧
    (taskIndex returnExample.s.tasks "a").1 = 0 ∧
    (returnExample.s.tasks.getD 0 default).state = TaskPassed ∧
    (returnExample.s.tasks.getD 0 default).«at» = 2 ∧
    lastImplementation (returnExample.s.tasks.getD 0 default) = 1 ∧
    ((returnAttested returnExample 1 default).2.s.tasks.getD 0 default).«at» = 1 := by sorry

def tellSegmentsExample : Stepping :=
  { s := { (default : State) with
      tasks := [{ (default : Task) with
        id := "dependent", «at» := 1, state := TaskRunning, needs := ["a"]
        line := [{ (default : LineStep) with role := Implementer, implements := true }] }],
      runs := [{ (default : Run) with
        task := "dependent", place := 1, role := Implementer
        claim := "worker", entry := 1, given := true }] },
    effects := [], «at» := 0 }

theorem failedTellSegments_coverage :
    (failedTellSegments tellSegmentsExample default ["a", "unneeded"]).map
      (fun p => (p.1, p.2.length)) = [("a", 1), ("unneeded", 0)] := by sorry

theorem returnInputTrace_coverage :
    let trace := (returnInputTrace returnExample (returnExample.s.tasks.getD 1 default)
      default default ["a", "b"]).1
    trace.map Prod.fst = ["a", "b"] ∧
    (trace.getD 0 default).2.1 = [] ∧
    (trace.getD 0 default).2.2 ≠ [] ∧
    (trace.getD 1 default).2.1 = (trace.getD 0 default).2.2 ∧
    (trace.getD 1 default).2.2 = (trace.getD 1 default).2.1 := by sorry

def returnDuplicateExample : Stepping :=
  { returnExample with s := { returnExample.s with
      tasks := [{ returnExample.s.tasks.getD 0 default with id := "b" },
                { returnExample.s.tasks.getD 1 default with needs := ["b"] }],
      evidence := [{ (default : Attestation) with
                     task := "b", attester := "b", position := 1, verdict := VerdictFail }] } }

theorem returnAttested_duplicate_coverage :
    implements (returnDuplicateExample.s.tasks.getD 1 default) = false ∧
    (returnDuplicateExample.s.tasks.getD 1 default).state ≠ TaskPassed ∧
    failedInputs returnDuplicateExample.s (returnDuplicateExample.s.tasks.getD 1 default) 1 0 = ["b", "b"] ∧
    (taskIndex returnDuplicateExample.s.tasks "b").1 = 0 ∧
    ((returnAttested returnDuplicateExample 1 default).2.s.tasks.getD 0 default).«at» = 1 ∧
    ((returnAttested returnDuplicateExample 1 default).2.s.tasks.getD 1 default).wait = WaitAttestation := by sorry

end Workflow

end ProgressLine
