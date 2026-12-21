import Cores.ProgressLine.Workflow.SettleAttest
import Cores.ProgressLine.Workflow.SettleKeeps
import Cores.ProgressLine.Workflow.SettleFixpoint

namespace ProgressLine
open _root_.Workflow

/-!
# The four passes of a `Settle`, in the order doc.go gives them

doc.go "A Settle at time t" (lines 671-695): the attestations settle; then each open run that is over ends; then,
where the issue is in the workflow and its tree neither lingers nor waits, each task held for its children at its
retro (or at its merge on the line of the retro beside the merge) is released; then, where the tree does not linger,
each carried join is made again. `settle_passes` states that a `Settle` is these four passes in this order, each one
from the stepping the one before it left: `AttestationsRepeated` (the settle of the attestations as LEGION's rule of
2026-12-18 01:41Z states it: its pass, `AttestationsSettled`, what `settle_moves` states, keeping the time, the open
runs and the settings, repeated until a pass changes nothing), `RunsEnded`, `HeldReleased` and `JoinedAgain`. A release
enters the task's place as a move enters it (`Entry` of Proofs.lean), and a hold that still holds the task is told as
a move tells it.

Restated for INFRA-6532 on 2026-12-18: the first pass was `AttestationsSettled`, which was the copy's settle; the
settle now repeats that pass, so the first pass is `AttestationsRepeated`, the chain of `AttestationsSettled` passes.
-/

namespace Workflow

namespace SettlePasses

open SettleRules SettleKeeps

set_option linter.unusedSimpArgs false

/-- doc.go: a task held for its children at its retro, or at its merge on a line that holds no retro, at a place of
its line. -/
def HeldAtRetro (t : Task) : Prop := (stepAt t t.«at»).2 = true ∧ t.state = TaskHeldForChildren ∧ HoldPoint t

instance (t : Task) : Decidable (HeldAtRetro t) := by unfold HeldAtRetro; infer_instance

/-- doc.go: the report of `t`'s last step, at the place that counts its steps (steps stand first on a line): that
step's row's Version, Role, Session, Commit as Head, Verdict, Summary and Report as Body, under its phase's handoff
word where the step's role writes that record; none where that place is no place of its line. -/
def lastStepReport (s : State) (t : Task) : Handoff :=
  if (stepAt t (stepCount t)).2 = true then
    let step := (stepAt t (stepCount t)).1
    let row := rowAt s.rows t.id (stepCount t) step.role
    { word := if (handoffOf step.phase).2 = step.role then (handoffOf step.phase).1 else "",
      version := row.version, role := row.role, session := row.session, head := row.commit, verdict := row.verdict,
      summary := row.summary, body := row.report }
  else default

/-- doc.go:697-699, a hold on the acceptance that still holds the task at index `k` of `X`, told as a move tells it,
with no phase-finished notice before it, from `X` to `Y`, whole: the task held for its children, the hold's code
added to its told codes where they lack it, and then the retro-held notice numbered after `X`'s last effect id;
nothing else. A move's hold also updates the running agents (`Entry`); a release does not move the task. -/
def HoldTold (X : Stepping) (k : Nat) (Y : Stepping) : Prop :=
  let T := X.s.tasks.getD k default
  let hold := retroHoldOf X.s T
  let fresh := !T.retroHeldTold.contains hold.1.code
  let held := { T with
    state := TaskHeldForChildren,
    retroHeldTold := if fresh = true then sortStrings (T.retroHeldTold ++ [hold.1.code]) else T.retroHeldTold }
  Y.s = { X.s with
    tasks := X.s.tasks.set k held,
    lastEffect := if fresh = true then X.s.lastEffect + 1 else X.s.lastEffect } ∧
  Y.effects = X.effects ++ (if fresh = true then [{ retroHeldOf X.s T hold.1 with id := X.s.lastEffect + 1 }] else [])

/-- doc.go's release of the task at index `k` of `X`, giving `Y`. A task not held for its children at its retro is
left. Where one of the three holds on the acceptance still holds it, that hold is told as a move tells it, with no
phase-finished notice before it (`HoldTold`). Where none does, the task runs again where it stands, MovedAt is the
event's time, and its place is entered as a move enters it, not moved back, with no reason and no notice of the move,
carrying the report of its last step. -/
def ReleaseOne (k : Nat) (X Y : Stepping) : Prop :=
  (¬ HeldAtRetro (X.s.tasks.getD k default) → Y = X) ∧
  (HeldAtRetro (X.s.tasks.getD k default) → (retroHoldOf X.s (X.s.tasks.getD k default)).2 = true →
    Y.«at» = X.«at» ∧ HoldTold X k Y) ∧
  (HeldAtRetro (X.s.tasks.getD k default) → (retroHoldOf X.s (X.s.tasks.getD k default)).2 = false →
    Y.«at» = X.«at» ∧ Y.s.movedAt = X.«at» ∧
      Entry { X with s.movedAt := X.«at» } k { X.s.tasks.getD k default with state := TaskRunning } false
        (lastStepReport X.s { X.s.tasks.getD k default with state := TaskRunning }) "" default [] Y.s Y.effects)

/-- doc.go's third pass from the stepping `B`: where OutOfWorkflow, Lingers or TreeWaits holds, nothing; else each
task, in task order, released by `ReleaseOne` from the stepping the task before it left. -/
def HeldReleased (B C : Stepping) : Prop :=
  SettleKeeps.Kept B C ∧
  (B.s.outOfWorkflow = true ∨ B.s.lingers = true ∨ B.s.treeWaits = true → C = B) ∧
  (B.s.outOfWorkflow = false → B.s.lingers = false → B.s.treeWaits = false →
    ∃ X : Nat → Stepping, X 0 = B ∧ X B.s.tasks.length = C ∧
      ∀ k < B.s.tasks.length, ReleaseOne k (X k) (X (k + 1)))

/-- One pass of doc.go's first pass from `st`: the settle's pass of the attestations, as `settle_moves` states it,
keeping the event's time, the open runs and the settings the later passes read. Each task does what its rule says
(`AttestRule`): made done where its attestation is complete, sent back to its first attesting place, or moved on; and
the pass is the chain of its tasks' steps from the tasks the rounds leave (`SettleAttest.SettleStep`). -/
def AttestationsSettled (st A : Stepping) : Prop :=
  SettleKeeps.Kept st A ∧
  ((st.s.attests = false ∨ st.s.lingers = true) → A = st) ∧
  A.s.applied = st.s.applied ∧ A.s.movedAt = st.s.movedAt ∧ A.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
  ∃ m, A.effects = st.effects ++ m ∧
    (∀ j, A.s.tasks.getD j default = st.s.tasks.getD j default ∨
         A.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
         (((st.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st.s.tasks.getD j default) = false) ∧
          ((A.s.tasks.getD j default).wait = WaitAttestation ∨
           ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st.s.tasks.getD j default).id) ∨
                    (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id) ∨
                    ((f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent ∨ f.kind = EffectAwaitChildren) ∧
                      f.owe.task = (st.s.tasks.getD j default).id)))) ∧
    (st.s.attests = true → st.s.lingers = false →
      (∀ j, j < st.s.tasks.length → SettleAttest.AttestRule st j (A.s.tasks.getD j default) m) ∧
      SettleAttest.SettleChain st A)

/-- One pass of the copy's settle meets `AttestationsSettled`. -/
theorem pass_settled (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    AttestationsSettled st (settlePass st) := by sorry

/-- One pass of doc.go's first pass from `x` to `y`: the rerun of the done attesters (`RerunDone.DoneRerun`), then the
settle's pass of the attestations (`AttestationsSettled`) from the stepping the rerun leaves. -/
def PassSettled (x y : Stepping) : Prop := ∃ R, RerunDone.DoneRerun x R ∧ AttestationsSettled R y

/-- One pass of the copy's settle meets `PassSettled`. -/
theorem passDone_settled (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    PassSettled st (settlePassDone st) := by sorry

/-- doc.go's first pass from `st`, as LEGION's rules of 2026-12-18 01:41Z and 15:08Z state it: the settle of the
attestations, a chain of passes from `st`, each `PassSettled` (the rerun of the done attesters, then the pass) and each
changing something, at most one more than the tasks, ending at `A`, where one more pass changes nothing. -/
def AttestationsRepeated (st A : Stepping) : Prop :=
  ∃ (k : Nat) (X : Nat → Stepping), k ≤ st.s.tasks.length + 1 ∧ X 0 = st ∧ X k = A ∧
    (∀ i, i < k → PassSettled (X i) (X (i + 1)) ∧ X (i + 1) ≠ X i) ∧ PassSettled A A

/-- The copy's settle of the attestations meets `AttestationsRepeated` (`SettleFixpoint.settle_repeats`). -/
theorem copy_repeated (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    AttestationsRepeated st (settleAttestations st) := by sorry

/-- A relation each pass's input stands in to its output, reflexive and transitive, holds from `AttestationsRepeated`'s
input to its output. -/
theorem AttestationsRepeated.rel {st A : Stepping} (h : AttestationsRepeated st A) (P : Stepping → Stepping → Prop)
    (hrefl : ∀ x, P x x) (htrans : ∀ a b c, P a b → P b c → P a c)
    (hstep : ∀ x y, PassSettled x y → P x y) : P st A := by sorry

/-- A pass keeps what the rerun and each pass of the attestations keep (`SettleKeeps.Kept`). -/
theorem PassSettled.kept {x y : Stepping} (h : PassSettled x y) : SettleKeeps.Kept x y := by sorry

/-- A pass keeps the tasks' ids. -/
theorem PassSettled.ids {x y : Stepping} (h : PassSettled x y) : y.s.tasks.map (·.id) = x.s.tasks.map (·.id) := by sorry

/-- `AttestationsRepeated` keeps what each pass keeps (`SettleKeeps.Kept`). -/
theorem AttestationsRepeated.kept {st A : Stepping} (h : AttestationsRepeated st A) : SettleKeeps.Kept st A := by sorry

/-- `AttestationsRepeated` keeps the tasks' ids, as each pass does. -/
theorem AttestationsRepeated.ids {st A : Stepping} (h : AttestationsRepeated st A) :
    A.s.tasks.map (·.id) = st.s.tasks.map (·.id) := by sorry

/-- On a plan that does not attest, or a tree that lingers, a pass leaves its input. -/
theorem PassSettled.idle {x y : Stepping} (h : PassSettled x y) (hi : x.s.attests = false ∨ x.s.lingers = true) :
    y = x := by sorry

/-- On a plan that does not attest, or a tree that lingers, `AttestationsRepeated` names its input: a pass changes
nothing there, so the chain has no pass. -/
theorem AttestationsRepeated.idle {st A : Stepping} (h : AttestationsRepeated st A)
    (hi : st.s.attests = false ∨ st.s.lingers = true) : A = st := by sorry

/-- Where every pass from `st` leaves `st`, `AttestationsRepeated` names `st`: the chain has no pass. -/
theorem AttestationsRepeated.still {st A : Stepping} (h : AttestationsRepeated st A)
    (hs : ∀ y, PassSettled st y → y = st) : A = st := by sorry

/-- `AttestationsRepeated` ends at a stepping its pass leaves. -/
theorem AttestationsRepeated.last {st A : Stepping} (h : AttestationsRepeated st A) : PassSettled A A := by sorry

/-- Where the tasks' ids are distinct, `AttestationsSettled` names the copy's pass. -/
theorem settled_eq_pass {x y : Stepping} (hN : (x.s.tasks.map (·.id)).Nodup) (h : AttestationsSettled x y) :
    y = settlePass x := by sorry

/-- Where the tasks' ids are distinct, `PassSettled` names the copy's pass: the rerun is the copy's, and so is the
pass from it (`settled_eq_pass`). -/
theorem passSettled_eq {x y : Stepping} (hN : (x.s.tasks.map (·.id)).Nodup) (h : PassSettled x y) :
    y = settlePassDone x := by sorry

/-- Where the tasks' ids are distinct, `AttestationsRepeated` names the copy's settle of the attestations: each pass is
the copy's (`passSettled_eq`), and the chain ends at the first pass that changes nothing. -/
theorem AttestationsRepeated.is_the_copy {st A : Stepping} (hN : (st.s.tasks.map (·.id)).Nodup)
    (h : AttestationsRepeated st A) : A = settleAttestations st := by sorry

/-- The settle that does nothing does not settle `completeCase`: its passed task's attestation is complete, and the
rule makes it done. -/
theorem identity_does_not_settle :
    ¬ AttestationsSettled SettleAttest.completeCase SettleAttest.completeCase := by sorry

/-! ## The copy's release meets the rule -/

theorem heldAtRetro_bool (t : Task) :
    HeldAtRetro t ↔ (!(stepAt t t.«at»).2 || t.state != TaskHeldForChildren) = false ∧ (heldBefore t).2 = true := by sorry

theorem lastReport_eq (s : State) (t : Task) : lastReport s t = lastStepReport s t := by sorry

theorem default_notice_kind : (default : Notice).kind = "" := by sorry

/-- A hold that still holds the task at index `k` is told as a move tells it (`HoldTold`). -/
theorem holdRetro_told {X : Stepping} {k : Nat} {hold : RetroHold}
    (hr : retroHoldOf X.s (X.s.tasks.getD k default) = (hold, true)) :
    HoldTold X k (holdRetro X k (X.s.tasks.getD k default) hold default) := by sorry

/-- The release loop after the tasks before `k`: a chain of releases from `B`, keeping what `Kept` names and every
task's id. -/
def ReleasedSoFar (B : Stepping) (k : Nat) (b : Stepping) : Prop :=
  ∃ X : Nat → Stepping, X 0 = B ∧ X k = b ∧ (∀ j < k, ReleaseOne j (X j) (X (j + 1))) ∧
    SettleKeeps.Kept B b ∧ b.s.tasks.map (·.id) = B.s.tasks.map (·.id)

theorem ReleasedSoFar.extend {B b b' : Stepping} {k : Nat} (h : ReleasedSoFar B k b) (hR : ReleaseOne k b b')
    (hK : SettleKeeps.Kept b b') (hI : b'.s.tasks.map (·.id) = b.s.tasks.map (·.id)) :
    ReleasedSoFar B (k + 1) b' := by sorry

/-- The task at index `k` of `b`, running again. -/
def runningAt (b : Stepping) (k : Nat) : Task := { b.s.tasks.getD k default with state := TaskRunning }

/-- `b` with the task at index `k` running again and `MovedAt` the stepping's time, as the release enters it. -/
def releasedFrom (b : Stepping) (k : Nat) : Stepping :=
  { { b with s.tasks := putTask b.s.tasks k (runningAt b k) } with s.movedAt := b.«at» }

theorem heldReleased_releaseHeldRetro (B : Stepping) (hN : (B.s.tasks.map (·.id)).Nodup) :
    HeldReleased B (releaseHeldRetro B) := by sorry

/-! ## A pass only adds effects -/

theorem output_prefix {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suffix : List Effect}
    {s' : State} {effs : List Effect} (h : EntryOutput next last ra pre suffix s' effs) :
    ∃ l, effs.map unId = pre.map unId ++ l := by sorry

theorem prefix_trans {a b c : List Effect} (h1 : ∃ l, b.map unId = a.map unId ++ l)
    (h2 : ∃ l, c.map unId = b.map unId ++ l) : ∃ l, c.map unId = a.map unId ++ l := by sorry

theorem prefix_append (a l : List Effect) : ∃ m, (a ++ l).map unId = a.map unId ++ m := by sorry

theorem prefix_of_out {B pre effs : List Effect} (hp : B <+: pre) (h : ∃ l, effs.map unId = pre.map unId ++ l) :
    ∃ l, effs.map unId = B.map unId ++ l := by sorry

theorem by_prop {P Q R G : Prop} (h1 : P → Q) (h2 : ¬ P → R) (hq : Q → G) (hr : R → G) : G := by sorry

theorem by_bool {b : Bool} {Q R G : Prop} (h1 : b = true → Q) (h2 : b = false → R) (hq : Q → G) (hr : R → G) :
    G := by sorry

/-- An entry only adds effects to its stepping's. -/
theorem Entry.prefix {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) : ∃ l, effs.map unId = B.effects.map unId ++ l := by sorry

/-- A release only adds effects. -/
theorem ReleaseOne.prefix {k : Nat} {X Y : Stepping} (h : ReleaseOne k X Y) :
    ∃ l, Y.effects.map unId = X.effects.map unId ++ l := by sorry

/-- The release pass only adds effects. -/
theorem HeldReleased.prefix {B C : Stepping} (h : HeldReleased B C) :
    ∃ l, C.effects.map unId = B.effects.map unId ++ l := by sorry

/-- Where no task is held at its retro, the release pass changes nothing. -/
theorem later_same {B C : Stepping} (hC : HeldReleased B C)
    (hn : ∀ k, k < B.s.tasks.length → ¬ HeldAtRetro (B.s.tasks.getD k default)) : C = B := by sorry

/-- The release pass keeps the linger the first pass kept. -/
theorem lingers_released {st A B C : Stepping} (hK : SettleKeeps.Kept st A) (hl : st.s.lingers = false)
    (hB : RunsEnded none A B) (hC : HeldReleased B C) : C.s.lingers = false := by sorry

/-- Where nothing is held at its retro, the later passes' effects and owed tasks are the run end's after the first
pass's, then the carried joins. -/
theorem later_effects {st A B C D : Stepping} (hK : SettleKeeps.Kept st A) (hl : st.s.lingers = false)
    (hB : RunsEnded none A B) (hC : HeldReleased B C) (hD : JoinedAgain C D)
    (hn : ∀ k, k < A.s.tasks.length → ¬ HeldAtRetro (A.s.tasks.getD k default)) :
    D.effects = A.effects ++ (runEnds A.s A.effects none).1 ++ numbered B.s.lastEffect (carriedJoins A.s.tasks) ∧
      D.s.owed = (runEnds A.s A.effects none).2.1 := by sorry

/-- Where nothing is held at its retro, the later passes keep whether the plan attests as the first pass left it. -/
theorem later_attests {st A B C D : Stepping} (hK : SettleKeeps.Kept st A) (hl : st.s.lingers = false)
    (hB : RunsEnded none A B) (hC : HeldReleased B C) (hD : JoinedAgain C D)
    (hn : ∀ k, k < A.s.tasks.length → ¬ HeldAtRetro (A.s.tasks.getD k default)) :
    D.s.attests = A.s.attests := by sorry

/-! ### Fixtures -/

/-- Task `a` is held for its children at its retro, place 2, with no hold left on the acceptance, and an open run of
its own retro's place that is not the retro of no phase; task `c` runs at its testing place waiting for a join a
re-admission carried. -/
def settleState : State := { (default : State) with
  issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", lastEffect := 4,
  tasks := [
    { (default : Task) with
      id := "a", «at» := 2, state := TaskHeldForChildren,
      line := [lineStep Implementing Implementer "i" true, lineStep Retro Implementer "i"] },
    { (default : Task) with
      id := "c", «at» := 1, state := TaskRunning, wait := WaitJoin, joinUnqueued := true, joinAttempt := 2,
      line := [lineStep Testing Tester "t"] }],
  openRuns := [
    { generation := 3, task := "a", place := 2, role := Implementer, claim := "i", entry := 1, retroOpen := false }] }

end SettlePasses

open SettleRules SettleKeeps SettlePasses

/-! ## A `Settle` -/

/--
doc.go "A Settle at time t": the attestations settle (`AttestationsRepeated`: its pass, what `settle_moves` states,
keeping the event's time, `OpenRuns` and the settings, repeated until a pass changes nothing, LEGION's rule of
2026-12-18 01:41Z); then each open run that is over ends, in `OpenRuns`' order
(`RunsEnded`); then each task held for its children at its retro, or at its merge on the line of the retro beside
the merge, is released where OutOfWorkflow, Lingers and TreeWaits are false (`HeldReleased`); then each carried join
is made again where Lingers is false (`JoinedAgain`); then each task whose own head's read lacks an input, and each
task that implements, passed or at the merge's gate, no run of which stands at its place in the current generation
(LEGION's decisions of 2026-12-17 06:33Z and 08:05Z), returns to its last implementation step, and each such passed
task that implements nothing is rejoined (08:05Z) (`returnLacking`, whose rule `LackingRules.returnLacking_spec`
states). Each pass works on the stepping the pass before it left, and the `Settle`'s state and effects are the last
one's.

`hN` is the input's distinct-task-ids contract, as `settle_moves` takes it: the step finds a task by its id.
-/
theorem settle_passes (s : State) (t : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    ∃ A B C D : Stepping,
      AttestationsRepeated { s, effects := [], «at» := t } A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ settle s t = ((returnLacking D).s, (returnLacking D).effects) := by sorry

/-- `settle_passes` over a step function `f`: doc.go "A Settle at time t", at every input with distinct task ids and
every event of kind `Settle`, whatever its other fields, `f`'s answer to it is the five passes in their order from the
event's time, the run end ending only the runs that are over. -/
def SettlePassesAt (f : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventSettle → (s.tasks.map (·.id)).Nodup →
    ∃ A B C D : Stepping,
      AttestationsRepeated { s, effects := [], «at» := e.«at» } A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ f s e = ((returnLacking D).s, (returnLacking D).effects)

/-- `SettlePassesAt` read at `NewSettle t`. -/
theorem SettlePassesAt.at_newSettle {f : State → Event → State × List Effect} (h : SettlePassesAt f) (s : State)
    (t : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    ∃ A B C D : Stepping,
      AttestationsRepeated { s, effects := [], «at» := t } A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ f s (NewSettle t) = ((returnLacking D).s, (returnLacking D).effects) := by sorry

theorem step_settle_at (s : State) (t : Core.Time) : step s (NewSettle t) = settle s t := by sorry

/-- The copy's `step` answers every event of kind `Settle` with `settle` at the event's time, reading no other field. -/
theorem step_settle_kind {s : State} {e : Event} (he : e.kind = EventSettle) : step s e = settle s e.«at» := by sorry

/-- The copy's `step` meets `SettlePassesAt`. -/
theorem settle_passes_step : SettlePassesAt step := by sorry

/-- The return pass changes nothing where the plan does not attest. -/
theorem returnLacking_not_attests {st : Stepping} (h : st.s.attests = false) : returnLacking st = st := by sorry

/-- The return pass takes no task that neither passed nor runs, and rejoins none. -/
theorem returnsLacking_state {s : State} {t : Task} (hp : t.state ≠ TaskPassed) (hr : t.state ≠ TaskRunning) :
    returnsLacking s t = false ∧ rejoinsUnread s t = false := by sorry

/-- A task that reads no implementation input holds every attestation head its read must hold. -/
theorem containsAttestationHeads_of_noInputs {s : State} {t : Task} (h : implementationInputs s.tasks t = []) :
    containsAttestationHeads s t = true := by sorry

/-- A task that reads no implementation input needs no attestation head. -/
theorem neededAttestationHeads_of_noInputs {s : State} {t : Task} (h : implementationInputs s.tasks t = []) :
    neededAttestationHeads s t = [] := by sorry

/-- For a task that reads no implementation input, a read of its own head stands for the inputs it needs now where it
covered the joined head and compared the inputs its join takes now, which are ready. -/
theorem readStands_of_noInputs {s : State} {t : Task} (h : implementationInputs s.tasks t = [])
    (hc : ownHeadCovered t = true) (hk : t.readComparedKnown = true) (hj : (joinInputs s.tasks t).2 = true)
    (he : t.readCompared = (joinInputs s.tasks t).1) : readStands s t = true := by sorry

/-- The return pass takes a task whose own current head's read stands for the inputs it needs now (`readStands`,
main's `ReadStands` at cybermonklabs/legion#9982's 22fa0ba1), whose join is current, that reads no implementation input
and whose own pull request did not move after its pass neither back nor to a rejoin: its read lacks nothing, it can be
read, and its pull request stands at its joined head. Restated at LEGION's decisions of 2026-12-17 06:33Z and 08:05Z,
which return or rejoin a task no read of whose head stands where its read is due and cannot be asked, and of 2026-12-18
08:34Z, which return or rejoin a task whose own pull request moved after its pass. -/
theorem returnsLacking_read {s : State} {t : Task} (hc : readStands s t = true)
    (hj : joinedCurrent s.tasks t = true) (hi : implementationInputs s.tasks t = [])
    (hm : pullMovedAfterPass t = false) :
    returnsLacking s t = false ∧ rejoinsUnread s t = false := by sorry

/-- The return pass changes nothing where it returns and rejoins no task. -/
theorem returnLacking_none {st : Stepping}
    (h : ∀ t ∈ st.s.tasks, returnsLacking st.s t = false ∧ rejoinsUnread st.s t = false) :
    returnLacking st = st := by sorry

/-- The return pass changes nothing where each task's own current head's read stands for the inputs it needs now (it
covered the joined head and compared the inputs the task's join takes now, main's `ReadStands` at 22fa0ba1), its join
is current, it reads no implementation input and its own pull request did not move after its pass, or it neither passed
nor waits for attestation. -/
theorem returnLacking_read {st : Stepping}
    (h : ∀ t ∈ st.s.tasks, (ownHeadCovered t = true ∧ t.readComparedKnown = true ∧
      t.readCompared = (joinInputs st.s.tasks t).1 ∧ joinedCurrent st.s.tasks t = true ∧
      implementationInputs st.s.tasks t = [] ∧ pullMovedAfterPass t = false) ∨
      t.state ≠ TaskPassed ∧ (t.state ≠ TaskRunning ∨ t.wait ≠ WaitAttestation)) :
    returnLacking st = st := by sorry

/-- A `Settle` of `settleState`: no attestation settle, as the plan does not attest; the run of `a`'s retro place is
over, as `a` is held for its children and stands in no step, and ends first; then `a` is released and its retro
entered, its task owed, `MovedAt` the event's time; then `c` is joined again at its attempt 2, Carried. -/
theorem settle_passes_coverage :
    (settleState.tasks.map (·.id)).Nodup ∧
    HeldAtRetro (settleState.tasks.getD 0 default) ∧ (retroHoldOf settleState (settleState.tasks.getD 0 default)).2 = false ∧
    RunOver settleState none (settleState.openRuns.getD 0 default) ∧
    JoinsAgain (settleState.tasks.getD 1 default) ∧
    let out := step settleState (NewSettle 300)
    out.2.map (·.kind) = [EffectEndStep, EffectOweTask, EffectOpen, EffectJoin] ∧
    (out.2.getD 0 default).step.task = "a" ∧ (out.2.getD 0 default).step.result = ResultStopped ∧
    (out.2.getD 1 default).owe.task = "a" ∧ (out.2.getD 1 default).owe.place = 2 ∧
    (out.2.getD 3 default).join.task = "c" ∧ (out.2.getD 3 default).join.attempt = 2 ∧
    (out.2.getD 3 default).join.carried = true ∧
    (out.1.tasks.getD 0 default).state = TaskRunning ∧ out.1.movedAt = 300 ∧
    (out.1.tasks.getD 1 default).joinUnqueued = false ∧ out.1.openRuns = [] := by sorry

namespace Acceptance.Settle

open SettlePasses

/-- `AttestationsSettled` holds `settle_moves`' relation. -/
theorem moves_of_settled {st A : Stepping} (h : AttestationsSettled st A) : MovesBody st A := by sorry

/-- One pass of the copy's settle of the attestations meets `AttestationsSettled`. Restated for INFRA-6532 on
2026-12-18: the copy's settle was one pass; it now repeats the pass, and `AttestationsSettled` states one pass. -/
theorem copy_settled (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    AttestationsSettled st (settlePass st) := by sorry

end Acceptance.Settle

end Workflow

end ProgressLine
