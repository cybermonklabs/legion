import Cores.ProgressLine.Workflow.SettleAttest

namespace ProgressLine
open _root_.Workflow

/-!
# A rejoin enables nothing (INFRA-6532, #10082)

A rejoin sends a task that implements nothing back to its first attesting place, waiting for its join (`Rejoined`): it
keeps the task's id, needs, line and heads, and its steps no longer stand passed. Every reader the settle of the
attestations decides by reads a task's steps passed only to require them: a join is ready only where each input
passed, a need is done only where it is done or passed and on main, an attester covers its inputs only where they
passed. So where the tasks `b` are the tasks `a` with some tasks rejoined (`RejoinLe a b`), each of those readers that
holds on `b` holds on `a`, and reads the same there: a ready join (`joinInputs_rej`), the needs done (`inputsDone_rej`),
an attestation complete (`complete_rej`) and an open gate (`gateOpen_rej`). The settle's fixpoint
(`SettleFixpoint.lean`) reads it: a pass's rejoins make nothing finishable, rejoinable or movable in the next pass.
-/

namespace Workflow

namespace RejoinMono

open SettleAttest

set_option linter.unusedSimpArgs false

/-! ## A rejoined task -/

theorem rejoined_stepsPassed (t : Task) : stepsPassed (Rejoined t) = false := by sorry

theorem rejoined_isDone (t : Task) : isDone (Rejoined t) = false := by sorry

theorem rejoined_inputDone (t : Task) : inputDone (Rejoined t) = false := by sorry

/-! ## Tasks with some rejoined -/

/-- `b` is `a` with some tasks rejoined. -/
def RejoinLe (a b : List Task) : Prop :=
  a.length = b.length ∧ ∀ i, b.getD i default = a.getD i default ∨ b.getD i default = Rejoined (a.getD i default)

theorem RejoinLe.refl (a : List Task) : RejoinLe a a := by sorry

/-- A field a rejoin keeps reads the same of both lists. -/
theorem RejoinLe.map {α : Type} {a b : List Task} (h : RejoinLe a b) (f : Task → α)
    (hf : ∀ t, f (Rejoined t) = f t) : b.map f = a.map f := by sorry

theorem RejoinLe.ids {a b : List Task} (h : RejoinLe a b) : b.map (·.id) = a.map (·.id) := by sorry

theorem RejoinLe.taskOf {a b : List Task} (h : RejoinLe a b) (id : String) :
    (Workflow.taskOf b id).2 = (Workflow.taskOf a id).2 ∧
      ((Workflow.taskOf b id).1 = (Workflow.taskOf a id).1 ∨
        (Workflow.taskOf b id).1 = Rejoined (Workflow.taskOf a id).1) := by sorry

/-- A task of `b` whose steps passed is `a`'s. -/
theorem RejoinLe.taskOf_passed {a b : List Task} (h : RejoinLe a b) (id : String)
    (hp : stepsPassed (Workflow.taskOf b id).1 = true) : Workflow.taskOf b id = Workflow.taskOf a id := by sorry

/-! ## Loops that stop early -/

/-- Two lists related element by element. -/
inductive All2 {α : Type} (rel : α → α → Prop) : List α → List α → Prop
  | nil : All2 rel [] []
  | cons {u v : α} {l m : List α} : rel u v → All2 rel l m → All2 rel (u :: l) (v :: m)

theorem forIn_congr_mem {α β : Type} (L : List α) (init : β) (f g : α → β → Id (ForInStep β))
    (h : ∀ a ∈ L, ∀ b, f a b = g a b) : forIn L init f = forIn L init g := by sorry

/-- A loop that stops early with a result where a check fails, and otherwise goes on with no result, ends with no
result only where the check held of every element. -/
theorem forIn_none_all {α R A : Type} (P : α → Prop) (f : α → Option R × A → Id (ForInStep (Option R × A)))
    (hf : ∀ a acc, (P a ∧ ∃ acc', f a (none, acc) = .yield (none, acc')) ∨
      ∃ r acc', f a (none, acc) = .done (some r, acc')) :
    ∀ (L : List α) (acc : A), (forIn L ((none : Option R), acc) f).1 = none → ∀ a ∈ L, P a
  := by sorry

/-- A loop whose only early stop is with the result `v` ends with no result or with `v`. -/
theorem forIn_some_val {α R A : Type} (v : R) (f : α → Option R × A → Id (ForInStep (Option R × A)))
    (hf : ∀ a acc, (∃ acc', f a (none, acc) = .yield (none, acc')) ∨ ∃ acc', f a (none, acc) = .done (some v, acc')) :
    ∀ (L : List α) (acc : A) (r : R), (forIn L ((none : Option R), acc) f).1 = some r → r = v
  := by sorry

/-- Two loops over related lists, each pass of the second the first's, or an early stop with a result: where the
second never stops early, both run alike. -/
theorem forIn_rel {α R A : Type} (rel : α → α → Prop) (fA fB : α → Option R × A → Id (ForInStep (Option R × A)))
    (h : ∀ u v acc, rel u v → fB u (none, acc) = fA v (none, acc) ∨ ∃ r acc', fB u (none, acc) = .done (some r, acc'))
    (hyA : ∀ v acc s', fA v (none, acc) = .yield s' → s'.1 = none) :
    ∀ (lB lA : List α), All2 rel lB lA → ∀ acc : A,
      (forIn lB ((none : Option R), acc) fB).1 = none →
        forIn lB ((none : Option R), acc) fB = forIn lA ((none : Option R), acc) fA
  := by sorry

theorem all2_self {α : Type} (l : List α) : All2 (· = ·) l l := by sorry

/-! ## What the joins read -/

theorem visitInputs_rej {a b : List Task} (h : RejoinLe a b) :
    ∀ (fuel : Nat) (id : String) (acc : List String × List String),
      visitInputs b fuel id acc = visitInputs a fuel id acc
  := by sorry

theorem implementationInputs_rej {a b : List Task} (h : RejoinLe a b) (t : Task) :
    implementationInputs b t = implementationInputs a t := by sorry

/-- The walk of `implementationInputs` finds only tasks that implement. -/
theorem visitInputs_found (tasks : List Task) : ∀ (fuel : Nat) (id : String) (acc : List String × List String),
    (∀ x ∈ acc.2, implements (taskOf tasks x).1 = true) →
    ∀ x ∈ (visitInputs tasks fuel id acc).2, implements (taskOf tasks x).1 = true
  := by sorry

/-- An implementation input of a task implements. -/
theorem mem_implementationInputs_implements {tasks : List Task} {t : Task} {id : String}
    (h : id ∈ implementationInputs tasks t) : implements (taskOf tasks id).1 = true := by sorry

/-- Where the join of `t` is ready, each task it joins passed. -/
theorem joinIds_passed (tasks : List Task) (t : Task) (hr : (joinInputs tasks t).2 = true) :
    ∀ id ∈ joinIds tasks t, stepsPassed (Workflow.taskOf tasks id).1 = true := by sorry

/-- Where the join of `t` is ready, each need and implementation input of it passed: one the join reads by
`joinIds_passed`, and a carried need it skips because the carried case reads only a passed need. -/
theorem joinInputs_passed (tasks : List Task) (t : Task) (hr : (joinInputs tasks t).2 = true) :
    ∀ id ∈ t.needs ++ implementationInputs tasks t, stepsPassed (Workflow.taskOf tasks id).1 = true := by sorry

/-- Where the join of `t` is ready on `b`, it is the same join on `a`. -/
theorem joinInputs_rej {a b : List Task} (h : RejoinLe a b) (t : Task) (hr : (joinInputs b t).2 = true) :
    joinInputs b t = joinInputs a t := by sorry

theorem joinedCurrent_rej {a b : List Task} (h : RejoinLe a b) (t : Task) (hr : (joinInputs b t).2 = true) :
    joinedCurrent b t = joinedCurrent a t := by sorry

theorem joinReady_rej {a b : List Task} (h : RejoinLe a b) (t : Task) (hr : (joinInputs b t).2 = true) :
    (joinInputs a t).2 = true := by sorry

theorem inputsDone_rej {a b : List Task} (h : RejoinLe a b) (t : Task) (hd : inputsDone b t = true) :
    inputsDone a t = true := by sorry

/-! ## What the attesters' coverage reads -/

/-- A state `sb` is `sa` with some tasks rejoined, as the attestation readers read it. -/
structure Rej (sa sb : State) : Prop where
  tasks : RejoinLe sa.tasks sb.tasks
  attests : sb.attests = sa.attests
  evidence : sb.evidence = sa.evidence

/-- A rejoin keeps the carried mark (`endedUnmerged`) of every task. -/
theorem RejoinLe.taskOf_ended {a b : List Task} (h : RejoinLe a b) (id : String) :
    (Workflow.taskOf b id).1.endedUnmerged = (Workflow.taskOf a id).1.endedUnmerged := by sorry

theorem attestedInputs_rej {sa sb : State} (h : Rej sa sb) (t : Task) (p : Int64) :
    attestedInputs sb t p = attestedInputs sa t p := by sorry

/-- The stale-evidence read (`ownEvidenceStale`) reads alike on `sa` and `sb`: a rejoin keeps every task's id and
passed head, the plan's attests and the evidence. -/
theorem ownEvidenceStale_rej {sa sb : State} (h : Rej sa sb) (t : Task) :
    ownEvidenceStale sb t = ownEvidenceStale sa t := by sorry

theorem attesterCovered_rejoined (s : State) (u : Task) : attesterCovered s (Rejoined u) = attesterCovered s u := by sorry

theorem implementationInputs_rejoined (tasks : List Task) (u : Task) :
    implementationInputs tasks (Rejoined u) = implementationInputs tasks u := by sorry

/-- Where an attester covers its inputs on `sb`, it covers them on `sa`: an input it reads passed on `sb` passed on
`sa`, at the same head. -/
theorem attesterCovered_rej {sa sb : State} (h : Rej sa sb) (t : Task) (hc : attesterCovered sb t = true) :
    attesterCovered sa t = true := by sorry

theorem visitReads_rej {a b : List Task} (h : RejoinLe a b) (to : String) :
    ∀ (fuel : Nat) (id : String) (seen : List String), visitReads b to fuel id seen = visitReads a to fuel id seen
  := by sorry

theorem reads_rej {a b : List Task} (h : RejoinLe a b) (fr to : String) : reads b fr to = reads a fr to := by sorry

theorem heldAttestationHeads_rej {sa sb : State} (h : Rej sa sb) (t : Task) :
    heldAttestationHeads sb t = heldAttestationHeads sa t := by sorry

theorem containsAttestationHeads_rej {sa sb : State} (h : Rej sa sb) (t : Task) :
    containsAttestationHeads sb t = containsAttestationHeads sa t := by sorry

theorem neededAttestationHeads_rej {sa sb : State} (h : Rej sa sb) (t : Task) :
    neededAttestationHeads sb t = neededAttestationHeads sa t := by sorry

/-- Where the join of `t` is ready on `sb`, a read of `t`'s own head stands on `sb` exactly where it stands on `sa`: a
rejoin keeps every input's passed head and the evidence (`readInputs`, main's `ReadStands`, #9982). -/
theorem readStands_rej {sa sb : State} (h : Rej sa sb) (t : Task) (hr : (joinInputs sb.tasks t).2 = true) :
    readStands sb t = readStands sa t := by sorry

/-- Where each task `b` rejoined implements nothing, `b` holds each task that implements as `a` does. -/
theorem RejoinLe.taskOf_implements {a b : List Task} (h : RejoinLe a b)
    (himp : ∀ i, b.getD i default ≠ a.getD i default → implements (a.getD i default) = false) (id : String)
    (hi : implements (Workflow.taskOf a id).1 = true) : Workflow.taskOf b id = Workflow.taskOf a id := by sorry

/-- Where each task `sb` rejoined implements nothing and `t`'s needs are done on `sb`, a read of `t`'s own head stands
on `sb` exactly where it stands on `sa`: a rejoin takes no need of `t` (a rejoined task is not done) and no
implementation input (each implements). -/
theorem readStands_rej_done {sa sb : State} (h : Rej sa sb)
    (himp : ∀ i, sb.tasks.getD i default ≠ sa.tasks.getD i default → implements (sa.tasks.getD i default) = false)
    (t : Task) (hd : inputsDone sb.tasks t = true) : readStands sb t = readStands sa t := by sorry

theorem rejoinLe_all2 : ∀ (a b : List Task), RejoinLe a b → All2 (fun u v => u = v ∨ u = Rejoined v) b a
  := by sorry

/-- Where the attesters reachable from `required` cover their inputs on `sb`, they do on `sa`, and the required ids
grow alike. -/
theorem attestedPass_rej {sa sb : State} (h : Rej sa sb) (required : List String) (x : List String × Bool)
    (hp : attestedPass sb required = some x) : attestedPass sa required = some x := by sorry

theorem growAttested_rej {sa sb : State} (h : Rej sa sb) :
    ∀ (fuel : Nat) (r : List String), growAttested sb fuel r = true → growAttested sa fuel r = true
  := by sorry

theorem taskAttested_rej {sa sb : State} (h : Rej sa sb) (task : String) (ht : taskAttested sb task = true) :
    taskAttested sa task = true := by sorry

theorem joinedCurrent_ready (tasks : List Task) (t : Task) (h : joinedCurrent tasks t = true) :
    (joinInputs tasks t).2 = true := by sorry

/-- **An attestation complete on `sb` is complete on `sa`**: a rejoin makes no task's attestation complete. -/
theorem complete_rej {sa sb : State} (h : Rej sa sb) (t : Task) (hc : AttestationComplete sb t) :
    AttestationComplete sa t := by sorry

/-- **A gate open on `sb` is open on `sa`**: a rejoined task holds the gate shut on both. -/
theorem gateOpen_rej {sa sb : State} (h : Rej sa sb) (t : Task) (hg : GateOpen sb t) : GateOpen sa t := by sorry

end RejoinMono

end Workflow

end ProgressLine
