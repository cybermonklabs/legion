import Cores.Workflow.SettlePasses

/-!
# The settle rule fixes the settle (INFRA-6532)

`Workflow.settle_moves` states a relation between one pass of the settle (`settlePass`, which `settleAttestations`
repeats until a pass changes nothing) and its input `st`: `MovesBody st out`
(`Acceptance.Settle.MovesBody`, beside `settle_moves`; `Acceptance.Settle.settleMovesFor_copy` checks it is the
statement word for word). `settle_passes` reads each pass of its first pass as `AttestationsSettled st out`, which is
`SettleKeeps.Kept st out ∧ MovesBody st out`.

Each relation fixes its output: two outputs of one input are one (`settle_moves_determines`, `settled_determines`).
Where the tasks' ids are distinct, the contract `settle_moves` takes, the copy's `settlePass` meets both, so each holds
of the copy's output and of nothing else (`settle_moves_is_the_copy`, `settled_is_the_copy`, `settle_moves_iff`).
These read the settle's pass; `ReportRuleSettle.settleRepeatsTo_iff` fixes the repeat. Where the plan does not attest
or the tree lingers, the relation names its output, the input.
Elsewhere the chain of the pass's steps (`SettleAttest.SettleChain`) names it, each part whole: it starts from the
rounds whole (`RoundsWrite`, which the copy's finish is, `finishAttested_eq`); a rejoin is `rejoinedFrom`; a queued
read (`QueuesRead`) is `queueAttestationRead` on the state the rounds leave; a move starts from the pass recorded
(`passedFrom`) and leaves its whole output at the input's time (`MovesFrom`: past the last place an `EntryOutput`
whose task's state reads the input's Attests, else the whole `Entry`); a held move is the gate read, then the wait
(`HeldMove`); any other task is left (`chain_determines`).

## The relation before the restatement, kept as a record

Before INFRA-6532 restated it, the relation did not fix its output: on an attesting plan whose tree does not linger
it admitted outputs the copy never gives. That relation is kept here under `Old` names (`OldMovesBody`, `OldSettled`,
and the parts they read: `OldMovesFrom`, `OldMovedOn`, `OldHeldMove`, `OldMovedStep`, `OldSettleStep`,
`OldAttestRule`, `OldSettleChain`, and `OldRejoinsWaiting`, the rejoin of a waiting task as it then read). The new
relation is at least as strong where the input does not attest, its tree lingers, or each task the old rule sent back
the rule still sends back (`RejoinsKept`; `oldMovesBody_of`, `oldSettled_of`), and each kernel-checked pair that
showed a part free is restated: the old relation admits the copy's output and that output with the one part changed,
the two differ in that part, and the new relation refuses the changed one.

- `soloCase` (ProofsSettle.lean) has one task `x` that waits for attestation at its one place, its implementer row
  completed. The copy moves `x` past that place, passed, and emits its phase-finished notice and the end of its run
  (`soloOut`, `soloOut_writes`). Each `free_<field>` is such a pair: 27 state fields and the effects (`free_effects`,
  ids; `free_effects_read`, a read the rule does not ask for) under `OldSettled`, and the time and the six `Kept`
  state fields under `OldMovesBody` only.
- `retroCase` is `soloCase` with a retro after `x`'s one step. The copy enters the retro: it keeps a run of the
  implementer there and owes the task. `free_runs_owed` gives the copy's output and `holdOut`, `x` held for its
  children at the retro with no run kept and nothing owed, both under `OldSettled`. They differ in the tasks, runs,
  owed tasks, Beneath, last effect id and effects (`holdOut_writes`).

The queued read and the two notices of a stall (`settlePass` in Step.lean) came after the restatement, and the
record keeps the statement from before them. A waiting task that implements nothing, whose work neither failed nor
requested changes nor is unreported, whose join is no longer current, and whose last join carried the snapshot its
gate reads now is no longer rejoined in three cases, none of which moves a task:

- no read of its head stands, its needs are done on the tasks the rounds leave and a run of it stands at its place
  (`QueuesRead`): the settle asks that read on the state the rounds leave (`step_queue`);
- no read of its head stands, none can be queued, and its join is blocked (`TellsUnreadStalled`): the settle tells the
  architect the stall (`tellGateStalled`, `step_unread`);
- a read of its head stands, its join is blocked, and its pass did not go stale (`TellsWorkStalled`, `passMoved`): the
  settle tells the architect the work its head lacks (`tellGateWorkStalled`, `step_stall`).

Where the join is not blocked and no read is queued, or a read of its head stands and its pass went stale (`passMoved`:
a commit that is no merge of main moved its own pull request off its joined head), the task still rejoins
(`RejoinsWaiting`).
Both relations hold a task for a verifier at its turn. Without a verifier, the old rule
rejoins each of these three cases (`OldRejoinsWaiting`), or leaves it where the line has no attesting
place (`oldStep_queue`, `oldStep_unread`, `oldStep_stall`). The new rule does not rejoin in these cases.
The disjointness and refusal theorems therefore require an attesting place and no verifier at the
task's turn. They compare one pass, not the repeated settle. Both relations use `rejoinedFrom` for the exact rejoin,
including first-join carry and, where the gate asks the join, its reason and its snapshot, which names the joined head.

Why the fields were free, and what fixes each now. In `OldMovedStep` the stepping `B` that a move starts from was tied
to the stepping before it only by `AttestFrame`: runs, owed, applied, `MovedAt`, each task's place, and effects that
are tells and reads; `MovedStep` and `MovedOn` now start the move from `passedFrom X k`, the stepping before it with the
pass recorded. Past the last place, `OldMovesFrom` fixed only the output's tasks, runs, rows and owed (from `B`) and
its effects up to their ids, and the task's state read `B`'s Attests (`doneState`); `MovesFrom` now states that output
whole and reads the input's Attests (doc.go 551, 558-559). An `Entry` chose its case on `B`'s Beneath, Resting,
OpenChildren, ChildrenWait, PullRequest and CloseHeld, which the stepping `passedFrom` names now fixes. Nothing in a
move tied the output's time to the input's; `MovedStep` now keeps it. The old `RoundsWrite` (now `RoundsFrame`, a
frame) and `AttestFrame` admitted tells and reads the rule does not ask for; `RoundsWrite` is now the rounds whole and
`HeldMove` the gate read whole.
-/

namespace Workflow.SettleDetermined

open Workflow SettleFrame SettleAttest SettlePasses Acceptance.Settle

instance (a b : Stepping) : Decidable (SettleKeeps.Kept a b) := by unfold SettleKeeps.Kept; infer_instance

instance (s : State) (T : Task) (m : List Effect) : Decidable (EndsStep s T m) := by
  unfold EndsStep
  infer_instance

/-! ## The relations fix the settle -/

/-- `settle_moves`' relation fixes its output: two outputs of one input are one. -/
theorem settle_moves_determines {st A A' : Stepping} (hA : MovesBody st A) (hA' : MovesBody st A') : A = A' := by
  by_cases h : st.s.attests = false ∨ st.s.lingers = true
  · exact (hA.1 h).trans (hA'.1 h).symm
  · have ha : st.s.attests = true := by
      cases hx : st.s.attests
      · exact absurd (Or.inl hx) h
      · rfl
    have hl : st.s.lingers = false := by
      cases hx : st.s.lingers
      · rfl
      · exact absurd (Or.inr hx) h
    obtain ⟨-, -, -, -, _m, -, -, hr⟩ := hA
    obtain ⟨-, -, -, -, _m', -, -, hr'⟩ := hA'
    exact chain_determines (hr ha hl).2 (hr' ha hl).2

/-- Where the tasks' ids are distinct, an output in `settle_moves`' relation is the copy's pass (`settlePass`). -/
theorem settle_moves_is_the_copy {st A : Stepping} (hN : (st.s.tasks.map (·.id)).Nodup) (hA : MovesBody st A) :
    A = settlePass st :=
  settle_moves_determines hA (settle_moves st hN)

/-- Where the tasks' ids are distinct, `settle_moves`' relation holds of the copy's pass and of nothing else. -/
theorem settle_moves_iff {st A : Stepping} (hN : (st.s.tasks.map (·.id)).Nodup) :
    MovesBody st A ↔ A = settlePass st := by
  refine ⟨settle_moves_is_the_copy hN, fun h => ?_⟩
  subst h
  exact settle_moves st hN

/-- `AttestationsSettled`, the first pass of `settle_passes`, fixes its output. -/
theorem settled_determines {st A A' : Stepping} (hA : AttestationsSettled st A) (hA' : AttestationsSettled st A') :
    A = A' :=
  settle_moves_determines (moves_of_settled hA) (moves_of_settled hA')

/-- Where the tasks' ids are distinct, an output in `AttestationsSettled` is the copy's pass (`settlePass`). -/
theorem settled_is_the_copy {st A : Stepping} (hN : (st.s.tasks.map (·.id)).Nodup) (hA : AttestationsSettled st A) :
    A = settlePass st :=
  settled_determines hA (copy_settled st hN)

/-- Where the tasks' ids are distinct, the relation refuses an output that differs from the copy's in any part `f`. -/
theorem refused {α : Type} {st A : Stepping} (hN : (st.s.tasks.map (·.id)).Nodup) (f : Stepping → α)
    (h : f (settlePass st) ≠ f A) : ¬ MovesBody st A :=
  fun hA => h (congrArg f (settle_moves_is_the_copy hN hA).symm)

/-- So does `AttestationsSettled`. -/
theorem settled_refused {α : Type} {st A : Stepping} (hN : (st.s.tasks.map (·.id)).Nodup) (f : Stepping → α)
    (h : f (settlePass st) ≠ f A) : ¬ AttestationsSettled st A :=
  fun hA => refused hN f h (moves_of_settled hA)

/-! ## The relation before the restatement -/

/-- `MovesFrom` before the restatement: past the last place it fixed only the output's tasks, runs, rows and owed tasks
and its effects up to their ids, the task's state read from `B`'s Attests. Like `MovesFrom`, it moves from the stepping
the task's leaving of its place leaves (`Leaves`, LEGION's decision of 2026-12-19 04:37:14Z), so the old relation and
the new compare the same move. -/
def OldMovesFrom (B : Stepping) (i : Nat) (c : Handoff) (ended : Notice) (w : StepRecord) (s' : State)
    (effs : List Effect) : Prop :=
  let T := B.s.tasks.getD i default
  let L := Leaves B T.id T.«at»
  let tail := [endStepOf (workedEnd w)]
  (T.«at» + 1 > Int64.ofNat T.line.length →
    s'.tasks = B.s.tasks.set i { T with state := doneState B.s T } ∧ s'.runs = B.s.runs ∧ s'.rows = B.s.rows ∧
      s'.owed = L.s.owed ∧ Same effs (L.effects ++ told ended ++ tail)) ∧
  (¬ T.«at» + 1 > Int64.ofNat T.line.length →
    Entry L i { T with «at» := T.«at» + 1 } false c "" ended tail s' effs)

/-- `MovedOn` before the restatement: the stepping `B` the move starts from was any that `AttestFrame` allows. -/
def OldMovedOn (st : Stepping) (k : Nat) (outT : Task) (outEffs : List Effect) : Prop :=
  let X := settleAt st k
  let T := st.s.tasks.getD k default
  let step := (stepAt T T.«at»).1
  let ending := endingOf X.s T step.phase (stepRow st.s T) (entryRun X.s.runs T.id T.«at» step.role).1
  ∃ B s' effs, X.s.tasks.getD k default = T ∧ AttestFrame X B ∧ B.s.tasks.getD k default = { T with wait := "" } ∧
    OldMovesFrom B k (rowHandoff step.phase (stepRow st.s T)) ending.1 ending.2 s' effs ∧
    (∃ l, outEffs = effs ++ l) ∧ DoneOrSame (s'.tasks.getD k default) outT

/-- `HeldMove` before the restatement: the rounds' frame and the tasks the rounds leave, then the task waiting (the
wait withdraws the starts still owed at its place, LEGION 2026-12-16 17:05Z, so the wait is no frame of the rounds). -/
def OldHeldMove (X : Stepping) (k : Nat) (Y : Stepping) : Prop :=
  ∃ M, RoundsFrame X M ∧ M.s.tasks = finishedTasks X.s ∧ Y = waitAttestation M k

/-- `MovedStep` before the restatement: a move's `B` chosen, its time free, its held move a frame. -/
def OldMovedStep (st : Stepping) (k : Nat) (X Y : Stepping) : Prop :=
  let T := st.s.tasks.getD k default
  let step := (stepAt T T.«at»).1
  let ending := endingOf X.s T step.phase (stepRow st.s T) (entryRun X.s.runs T.id T.«at» step.role).1
  ((¬ GateRead T ∨ GateOpensAt X k) →
    ∃ B, AttestFrame X B ∧ B.s.tasks.getD k default = { T with wait := "" } ∧
      OldMovesFrom B k (rowHandoff step.phase (stepRow st.s T)) ending.1 ending.2 Y.s Y.effects) ∧
  (GateRead T → ¬ GateOpensAt X k →
    (∃ M, AttestFrame X M ∧ Y = waitAttestation M k) ∧ (Y.s.tasks.getD k default).wait = WaitAttestation ∧
      (Y.s.tasks.getD k default).state ≠ TaskPassed ∧ OldHeldMove X k Y)

/-- `RejoinsWaiting` before the queued read and the notices of a stall (`settlePass` in Step.lean): such a task
that implements nothing, its work failed, requested changes or is unreported, or its join no longer current, whatever
snapshot its last join carried. It is `RejoinsWaiting`, `QueuesRead`, `TellsUnreadStalled` or `TellsWorkStalled`
(`oldWaiting_iff`). -/
def OldRejoinsWaiting (s : State) (t : Task) : Prop :=
  implements t = false ∧ WaitsSettled s t ∧
    (WorkRejected s t ∨ WorkUnreported s t ∨ joinedCurrent s.tasks t = false)

/-- The old waiting rule, with the same idle and carried first-join cases as the new rule. -/
def OldRejoins (s : State) (t : Task) : Prop :=
  RejoinsIdle s t ∨ OldRejoinsWaiting s t ∨ RejoinsUnjoined s t

/-- The old step rejoins instead of queueing or telling, but still holds for a verifier. -/
def OldSettleStep (st : Stepping) (k : Nat) (X Y : Stepping) : Prop :=
  let T := st.s.tasks.getD k default
  (OldRejoins st.s T →
    ((stepAt T (firstAttesting T)).2 = true → Y = rejoinedFrom X k (decide (RejoinsUnjoined st.s T))) ∧
    ((stepAt T (firstAttesting T)).2 = false → Y = X)) ∧
  (SettleAttest.MovesOn st.s T → OldMovedStep st k X Y) ∧
  (¬ OldRejoins st.s T → ¬ SettleAttest.MovesOn st.s T → Y = X)

/-- The old rule, before queueing reads and telling stalls in place of rejoining. -/
def OldAttestRule (st : Stepping) (j : Nat) (outT : Task) (m : List Effect) : Prop :=
  let s := st.s
  let T := st.s.tasks.getD j default
  (T.state = TaskPassed → AttestationComplete s T → outT = { T with state := TaskDone, wait := "" }) ∧
  (OldRejoins s T → (stepAt T (firstAttesting T)).2 = true →
    (aTaskVerifies (settleAt st j).s.tasks = false → outT = Rejoined T ∧ AsksJoin T m) ∧
    (aTaskVerifies (settleAt st j).s.tasks = true → DoneOrSame (verifyingHeld T) outT)) ∧
  (SettleAttest.MovesOn s T → (¬ GateRead T ∨ GateOpensAt (settleAt st j) j) →
    EndsStep s T m ∧ OldMovedOn st j outT (st.effects ++ m)) ∧
  (SettleAttest.MovesOn s T → GateRead T → ¬ GateOpensAt (settleAt st j) j →
    outT.wait = WaitAttestation ∧ outT.state ≠ TaskPassed) ∧
  (((finishedTasks s).getD j default).state = TaskDone → outT = (finishedTasks s).getD j default) ∧
  (T.state = TaskPassed → ReadDue s T → AsksRead s T (st.effects ++ m)) ∧
  (outT.state = TaskDone → T.state ≠ TaskDone → DoneOrigin st j)

/-- `SettleChain` before the restatement: it started from a frame of the rounds (`RoundsFrame`). -/
def OldSettleChain (st A : Stepping) : Prop :=
  ∃ X : Nat → Stepping, Keeps3 st.s (X 0).s ∧ AttestFrame st (X 0) ∧ (X 0).s.tasks = finishedTasks st.s ∧
    X (finishedTasks st.s).length = A ∧
    (∀ k, k < (finishedTasks st.s).length → OldSettleStep st k (X k) (X (k + 1))) ∧ RoundsFrame st (X 0)

/-- `settle_moves`' relation before the restatement. -/
def OldMovesBody (st out : Stepping) : Prop :=
    ((st.s.attests = false ∨ st.s.lingers = true) → out = st) ∧
    out.s.applied = st.s.applied ∧ out.s.movedAt = st.s.movedAt ∧ out.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    ∃ m, out.effects = st.effects ++ m ∧
      (∀ j, out.s.tasks.getD j default = st.s.tasks.getD j default ∨
           out.s.tasks.getD j default = { st.s.tasks.getD j default with state := TaskDone, wait := "" } ∨
           (((st.s.tasks.getD j default).wait = WaitAttestation ∨ implements (st.s.tasks.getD j default) = false) ∧
            ((out.s.tasks.getD j default).wait = WaitAttestation ∨
             ∃ f ∈ m, (f.kind = EffectEndStep ∧ f.step.task = (st.s.tasks.getD j default).id) ∨
                      (f.kind = EffectJoin ∧ f.join.task = (st.s.tasks.getD j default).id))) ∨
           (holdable (st.s.tasks.getD j default) = true ∧
            out.s.tasks.getD j default = { st.s.tasks.getD j default with wait := WaitVerifying })) ∧
      (st.s.attests = true → st.s.lingers = false →
        (∀ j, j < st.s.tasks.length → OldAttestRule st j (out.s.tasks.getD j default) m) ∧
        OldSettleChain st out)

/-- `AttestationsSettled` before the restatement. -/
def OldSettled (st A : Stepping) : Prop := SettleKeeps.Kept st A ∧ OldMovesBody st A

/-! ### The new relation is at least as strong -/

/-- A task that rejoins waiting rejoins by the rule before the queued read. -/
theorem waiting_old {s : State} {t : Task} (h : RejoinsWaiting s t) : OldRejoinsWaiting s t := by
  obtain ⟨hi, hw, hr | hu | ⟨hj, -⟩⟩ := h
  · exact ⟨hi, hw, Or.inl hr⟩
  · exact ⟨hi, hw, Or.inr (Or.inl hu)⟩
  · exact ⟨hi, hw, Or.inr (Or.inr hj)⟩

/-- So does a task whose read is now queued. -/
theorem queues_old {s : State} {t : Task} (h : QueuesRead s t) : OldRejoinsWaiting s t := by
  obtain ⟨hi, hw, -, -, hj, -⟩ := h
  exact ⟨hi, hw, Or.inr (Or.inr hj)⟩

/-- And a task whose blocked work is now told. -/
theorem stalls_old {s : State} {t : Task} (h : TellsWorkStalled s t) : OldRejoinsWaiting s t := by
  obtain ⟨hi, hw, -, -, hj, -⟩ := h
  exact ⟨hi, hw, Or.inr (Or.inr hj)⟩

/-- And a task whose stall is told where no read of its head stands and none is queued. -/
theorem unread_old {s : State} {t : Task} (h : TellsUnreadStalled s t) : OldRejoinsWaiting s t := by
  obtain ⟨hi, hw, -, -, hj, -⟩ := h
  exact ⟨hi, hw, Or.inr (Or.inr hj)⟩

/-- The rejoin before the queued read is the rejoin now, the queued read, or one of the two notices of a stall. -/
theorem oldWaiting_iff {s : State} {t : Task} :
    OldRejoinsWaiting s t ↔
      RejoinsWaiting s t ∨ QueuesRead s t ∨ TellsUnreadStalled s t ∨ TellsWorkStalled s t := by
  constructor
  · rintro ⟨hi, hw, hr | hu | hj⟩
    · exact Or.inl ⟨hi, hw, Or.inl hr⟩
    · exact Or.inl ⟨hi, hw, Or.inr (Or.inl hu)⟩
    · by_cases hr : WorkRejected s t
      · exact Or.inl ⟨hi, hw, Or.inl hr⟩
      · by_cases hu : WorkUnreported s t
        · exact Or.inl ⟨hi, hw, Or.inr (Or.inl hu)⟩
        · cases hg : gateSnapshotSame s t
          · exact Or.inl ⟨hi, hw, Or.inr (Or.inr ⟨hj, Or.inl hg⟩)⟩
          · cases hs : readStands s t
            · cases hd : inputsDone (finishedTasks s) t
              · cases hb : t.joinBlocked
                · exact Or.inl ⟨hi, hw, Or.inr (Or.inr ⟨hj, Or.inr ⟨Or.inl hb, Or.inr (Or.inl hd)⟩⟩)⟩
                · exact Or.inr (Or.inr (Or.inl ⟨hi, hw, hr, hu, hj, hg, hs, Or.inl hd, hb⟩))
              · cases hn : (latestRunAt s.runs t.id t.«at»).2
                · cases hb : t.joinBlocked
                  · exact Or.inl ⟨hi, hw, Or.inr (Or.inr ⟨hj, Or.inr ⟨Or.inl hb, Or.inr (Or.inr hn)⟩⟩)⟩
                  · exact Or.inr (Or.inr (Or.inl ⟨hi, hw, hr, hu, hj, hg, hs, Or.inr hn, hb⟩))
                · exact Or.inr (Or.inl ⟨hi, hw, hr, hu, hj, hg, hs, hd, hn⟩)
            · cases hb : t.joinBlocked
              · exact Or.inl ⟨hi, hw, Or.inr (Or.inr ⟨hj, Or.inr ⟨Or.inl hb, Or.inl hs⟩⟩)⟩
              · cases hm : passMoved s t
                · exact Or.inr (Or.inr (Or.inr ⟨hi, hw, hr, hu, hj, hg, hs, hb, hm⟩))
                · exact Or.inl ⟨hi, hw, Or.inr (Or.inr ⟨hj, Or.inr ⟨Or.inr hm, Or.inl hs⟩⟩)⟩
  · rintro (h | h | h | h)
    · exact waiting_old h
    · exact queues_old h
    · exact unread_old h
    · exact stalls_old h

/-- A task that moves on by the rule goes back by no rule before the queued read. -/
theorem moves_not_oldWaiting {s : State} {t : Task} (h : SettleAttest.MovesOn s t) : ¬ OldRejoinsWaiting s t :=
  fun hw => h.2.1 ⟨hw.1, hw.2.2⟩

/-- A task that waits settled is not idle: it runs and waits for its attestation. -/
theorem settled_not_idle {s : State} {t : Task} (h : WaitsSettled s t) : ¬ RejoinsIdle s t := by
  rintro ⟨-, -, -, hs | ⟨-, hw, -⟩, -⟩
  · exact running_ne_passed' (h.1.symm.trans hs)
  · exact (show ("" : String) ≠ WaitAttestation by decide) (hw.symm.trans h.2.1)

/-- A task whose read is queued does not rejoin waiting: its work stands, the snapshot its last join carried is the
one its gate reads now, no read of its head stands, its needs are done on the tasks the rounds leave, and a run of it
stands at its place. -/
theorem queues_not_waiting {s : State} {t : Task} (h : QueuesRead s t) : ¬ RejoinsWaiting s t := by
  obtain ⟨-, -, hr', hu', -, hg', hs', hd', hn'⟩ := h
  rintro ⟨-, -, hr | hu | ⟨-, hg | ⟨-, hs | hd | hn⟩⟩⟩
  · exact hr' hr
  · exact hu' hu
  · exact Bool.false_ne_true (hg.symm.trans hg')
  · exact Bool.false_ne_true (hs'.symm.trans hs)
  · exact Bool.false_ne_true (hd.symm.trans hd')
  · exact Bool.false_ne_true (hn.symm.trans hn')

/-- A task whose stall is told where no read can be queued does not rejoin waiting: its work stands, the snapshot its
last join carried is the one its gate reads now, its join is blocked, and no read of its head stands, so its pass did
not go stale (`passMoved` needs that read). -/
theorem unread_not_waiting {s : State} {t : Task} (h : TellsUnreadStalled s t) : ¬ RejoinsWaiting s t := by
  obtain ⟨-, -, hr', hu', -, hg', hs', -, hb'⟩ := h
  rintro ⟨-, -, hr | hu | ⟨-, hg | ⟨hb | hm, -⟩⟩⟩
  · exact hr' hr
  · exact hu' hu
  · exact Bool.false_ne_true (hg.symm.trans hg')
  · exact Bool.false_ne_true (hb.symm.trans hb')
  · exact Bool.false_ne_true (hs'.symm.trans (readStands_of_passMoved hm))

/-- Nor does a task whose blocked work is told: its work stands, the snapshot its last join carried is the one its gate
reads now, its join is blocked, and its pass did not go stale (`passMoved`). -/
theorem stalls_not_waiting {s : State} {t : Task} (h : TellsWorkStalled s t) : ¬ RejoinsWaiting s t := by
  obtain ⟨-, -, hr', hu', -, hg', -, hb', hm'⟩ := h
  rintro ⟨-, -, hr | hu | ⟨-, hg | ⟨hb | hm, -⟩⟩⟩
  · exact hr' hr
  · exact hu' hu
  · exact Bool.false_ne_true (hg.symm.trans hg')
  · exact Bool.false_ne_true (hb.symm.trans hb')
  · exact Bool.false_ne_true (hm'.symm.trans hm)

theorem queues_not_rejoins {s : State} {t : Task} (h : QueuesRead s t) : ¬ Rejoins s t := by
  rintro (hi | hw | hu)
  · exact settled_not_idle h.2.1 hi
  · exact queues_not_waiting h hw
  · exact hu.2.2.2.2.2.2.1 h.2.1.2.2.2.2

theorem unread_not_rejoins {s : State} {t : Task} (h : TellsUnreadStalled s t) : ¬ Rejoins s t := by
  rintro (hi | hw | hu)
  · exact settled_not_idle h.2.1 hi
  · exact unread_not_waiting h hw
  · exact hu.2.2.2.2.2.2.1 h.2.1.2.2.2.2

theorem stalls_not_rejoins {s : State} {t : Task} (h : TellsWorkStalled s t) : ¬ Rejoins s t := by
  rintro (hi | hw | hu)
  · exact settled_not_idle h.2.1 hi
  · exact stalls_not_waiting h hw
  · exact hu.2.2.2.2.2.2.1 h.2.1.2.2.2.2

/-- None of those tasks moves on: it implements nothing and its join is no longer current. -/
theorem queues_not_moves {s : State} {t : Task} (h : QueuesRead s t) : ¬ SettleAttest.MovesOn s t :=
  fun hm => moves_not_oldWaiting hm (queues_old h)

theorem unread_not_moves {s : State} {t : Task} (h : TellsUnreadStalled s t) : ¬ SettleAttest.MovesOn s t :=
  fun hm => moves_not_oldWaiting hm (unread_old h)

theorem stalls_not_moves {s : State} {t : Task} (h : TellsWorkStalled s t) : ¬ SettleAttest.MovesOn s t :=
  fun hm => moves_not_oldWaiting hm (stalls_old h)

/-- Each task of the input that the rule before the queued read sent back (`OldRejoinsWaiting`) the rule still sends
back (`RejoinsWaiting`): no task of it has another step in place of that rejoin. -/
def RejoinsKept (st : Stepping) : Prop :=
  ∀ j, j < st.s.tasks.length →
    OldRejoinsWaiting st.s (st.s.tasks.getD j default) → RejoinsWaiting st.s (st.s.tasks.getD j default)

theorem stamped_unId : ∀ (L : Core.EffectID) (l : List Effect), (stamped L l).map unId = l.map unId
  | _, [] => rfl
  | L, e :: l => congrArg (List.cons (unId e)) (stamped_unId (L + 1) l)

theorem toldAt_unId (n : Notice) (id : Core.EffectID) : (toldAt n id).map unId = (told n).map unId := by
  unfold toldAt told
  split <;> rfl

/-- The whole move is a move of the old statement, where its stepping attests as the input does. -/
theorem oldMovesFrom_of {s : State} {B : Stepping} {i : Nat} {c : Handoff} {e : Notice} {w : StepRecord}
    {s' : State} {effs : List Effect} (h : MovesFrom s B i c e w s' effs) (hs : B.s.attests = s.attests) :
    OldMovesFrom B i c e w s' effs := by
  unfold MovesFrom at h
  unfold OldMovesFrom
  dsimp only at h ⊢
  have hD : doneState s (B.s.tasks.getD i default) = doneState B.s (B.s.tasks.getD i default) := by
    unfold doneState
    rw [hs]
  refine ⟨fun hl => ?_, h.2⟩
  obtain ⟨h1, h2⟩ := h.1 hl
  subst h1 h2
  refine ⟨?_, rfl, rfl, rfl, ?_⟩
  · show B.s.tasks.set i { B.s.tasks.getD i default with state := doneState s (B.s.tasks.getD i default) } = _
    rw [hD]
  · simp only [Same, List.map_append, stamped_unId, toldAt_unId]

/-- The whole held move is a held move of the old statement. -/
theorem oldHeld_of {X Y : Stepping} {k : Nat} (h : HeldMove X k Y) : OldHeldMove X k Y := by
  have e : Y = waitAttestation (gateRead X k) k := h
  exact ⟨gateRead X k, (roundsFrame_gateRead X k).1, (roundsFrame_gateRead X k).2, e⟩

theorem oldMovedStep_of {st : Stepping} {k : Nat} {X Y : Stepping} (h : MovedStep st k X Y)
    (hX : X.s.attests = st.s.attests) : OldMovedStep st k X Y := by
  unfold MovedStep at h
  unfold OldMovedStep
  dsimp only at h ⊢
  refine ⟨fun g => ?_, fun g1 g2 => ?_⟩
  · obtain ⟨h1, h2, -, h4⟩ := h.1 g
    exact ⟨passedFrom X k, h1, h2, oldMovesFrom_of h4 ((passedFrom_attests X k).trans hX)⟩
  · obtain ⟨h1, h2, h3, h4⟩ := h.2 g1 g2
    exact ⟨h1, h2, h3, oldHeld_of h4⟩

/-- A task's settle leaves the stepping as it was where the rule before the queued read neither sent the task back nor
moved it on: the rule now neither sends it back, nor moves it on, nor takes another step in place of a rejoin. -/
theorem step_left {st : Stepping} {k : Nat} {X Y : Stepping} (h : SettleStep st k X Y)
    (hr : ¬ OldRejoins st.s (st.s.tasks.getD k default))
    (hm : ¬ SettleAttest.MovesOn st.s (st.s.tasks.getD k default)) : Y = X := by
  unfold SettleStep at h
  dsimp only at h
  exact (h.2.2 (fun c => hr (Or.imp_right (Or.imp_left waiting_old) c)) hm).2.2.2
    (fun c => hr (Or.inr (Or.inl (queues_old c))))
    (fun c => hr (Or.inr (Or.inl (unread_old c))))
    (fun c => hr (Or.inr (Or.inl (stalls_old c))))

/-- A task's settle is its settle before the restatement where the rule still sends back the task the rule before the
queued read sent back; where it does not, the old settle rejoined the task (`oldStep_queue`). -/
theorem oldSettleStep_of {st : Stepping} {k : Nat} {X Y : Stepping} (h : SettleStep st k X Y)
    (hX : X.s.attests = st.s.attests)
    (hk : OldRejoinsWaiting st.s (st.s.tasks.getD k default) → RejoinsWaiting st.s (st.s.tasks.getD k default)) :
    OldSettleStep st k X Y := by
  have hL := step_left h
  unfold SettleStep at h
  unfold OldSettleStep
  dsimp only at h ⊢
  exact ⟨fun hr => h.1 (Or.imp_right (Or.imp_left hk) hr), fun hm => oldMovedStep_of (h.2.1 hm) hX, hL⟩

/-- An entry keeps whether the plan attests. -/
theorem entry_attests {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect}
    (h : Entry B i T' mb c reason ended suffix s' effs) : s'.attests = B.s.attests := by
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect},
      EntryOutput next last ra pre suf s' effs → s'.attests = next.attests :=
    fun ho => by rw [ho.1]
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact (hout (h3 hh hc ha)).trans rfl
      · refine SettleAttest.by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => (hout ho).trans rfl) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine SettleAttest.by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht)) (fun ho => (hout ho).trans rfl)
          (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact SettleAttest.by_bool j6 j7 (fun ho => (hout ho).trans rfl) (fun ho => (hout ho).trans rfl)
    · exact (hout (h2 hh hc)).trans rfl
  · exact (hout (h1 hh)).trans rfl

/-- A move keeps whether the plan attests. -/
theorem movesFrom_attests {s : State} {B : Stepping} {i : Nat} {c : Handoff} {e : Notice} {w : StepRecord}
    {s' : State} {effs : List Effect} (h : MovesFrom s B i c e w s' effs) : s'.attests = B.s.attests := by
  unfold MovesFrom at h
  dsimp only at h
  by_cases hl : (B.s.tasks.getD i default).«at» + 1 > Int64.ofNat (B.s.tasks.getD i default).line.length
  · rw [(h.1 hl).1]
    try rfl
  · have he := entry_attests (h.2 hl)
    exact he

private theorem rejoinedFrom_attests (X : Stepping) (k : Nat) (c : Bool) :
    (rejoinedFrom X k c).s.attests = X.s.attests := by
  by_cases hv : aTaskVerifies X.s.tasks = true
  · rw [rejoinedFrom_verifying X k hv]
    rcases waitVerifying_cases X k with e | ⟨-, e⟩ <;> rw [e] <;> try rfl
  · simp [rejoinedFrom, hv]

private theorem gateStepResult_attests (T : Task) (k : Nat) (X normal : Stepping)
    (hn : normal.s.attests = X.s.attests) : (GateStepResult T k X normal).s.attests = X.s.attests := by
  unfold GateStepResult
  split
  · split
    · exact rejoinedFrom_attests _ _ _
    · rfl
  · exact hn

/-- A task's settle keeps whether the plan attests. -/
theorem step_attests {st : Stepping} {k : Nat} {X Y : Stepping} (h : SettleStep st k X Y) :
    Y.s.attests = X.s.attests := by
  unfold SettleStep at h
  dsimp only at h
  by_cases hr : Rejoins st.s (st.s.tasks.getD k default)
  · cases hok : (stepAt (st.s.tasks.getD k default) (firstAttesting (st.s.tasks.getD k default))).2
    · have e := (h.1 hr).2 hok
      subst e
      rfl
    · have e := (h.1 hr).1 hok
      rw [e]
      exact rejoinedFrom_attests _ _ _
  · by_cases hm : SettleAttest.MovesOn st.s (st.s.tasks.getD k default)
    · have hM := h.2.1 hm
      unfold MovedStep at hM
      dsimp only at hM
      by_cases hg : ¬ GateRead (st.s.tasks.getD k default) ∨ GateOpensAt X k
      · obtain ⟨-, -, -, m⟩ := hM.1 hg
        exact (movesFrom_attests m).trans (passedFrom_attests X k)
      · have hg1 : GateRead (st.s.tasks.getD k default) := Decidable.byContradiction fun h => hg (Or.inl h)
        have hg2 : ¬ GateOpensAt X k := fun h => hg (Or.inr h)
        have e : Y = waitAttestation (gateRead X k) k := (hM.2 hg1 hg2).2.2.2
        subst e
        exact (waitAttestation_attests _ k).trans (keeps4_attests (roundsFrame_gateRead X k).1.1)
    · by_cases hq : QueuesRead st.s (st.s.tasks.getD k default)
      · rw [(h.2.2 hr hm).1 hq]
        exact gateStepResult_attests _ _ _ _ (attests_queue X _ _)
      · by_cases hu : TellsUnreadStalled st.s (st.s.tasks.getD k default)
        · rw [(h.2.2 hr hm).2.1 hu]
          exact gateStepResult_attests _ _ _ _ (attests_tellGate X _)
        · by_cases hs : TellsWorkStalled st.s (st.s.tasks.getD k default)
          · rw [(h.2.2 hr hm).2.2.1 hs]
            exact gateStepResult_attests _ _ _ _ (attests_tellWork X _)
          · have e := (h.2.2 hr hm).2.2.2 hq hu hs
            subst e
            rfl

/-- The rounds keep the number of the tasks. -/
theorem finished_length (st : Stepping) : (finishedTasks st.s).length = st.s.tasks.length :=
  (congrArg List.length (SettleAttest.finishAttested_tasks st)).symm.trans
    (length_of_ids (whole_finishAttested st).1.2.2.1)

/-- A chain of the pass's steps from an input whose rejoins are kept is a chain of the steps before the restatement. -/
theorem oldChain_of {st A : Stepping} (h : SettleChain st A) (hq : RejoinsKept st) : OldSettleChain st A := by
  obtain ⟨X, hK, hAF, ht, hend, hs, hR⟩ := h
  have hA : ∀ k, k ≤ (finishedTasks st.s).length → (X k).s.attests = st.s.attests := by
    intro k
    induction k with
    | zero => intro _; exact keeps4_attests (roundsFrame_of_write hR).1
    | succ k ih => intro hk; exact (step_attests (hs k (by omega))).trans (ih (by omega))
  have hl := finished_length st
  exact ⟨X, hK, hAF, ht, hend, fun k hk => oldSettleStep_of (hs k hk) (hA k (by omega)) (hq k (by omega)),
    roundsFrame_of_write hR⟩

theorem oldMovedOn_of {st : Stepping} {k : Nat} {outT : Task} {effs : List Effect} (h : MovedOn st k outT effs) :
    OldMovedOn st k outT effs := by
  obtain ⟨s', effs', h1, h2, h3, h4, h5, h6⟩ := h
  exact ⟨passedFrom (settleAt st k) k, s', effs', h1, h2, h3,
    oldMovesFrom_of h4 ((passedFrom_attests _ k).trans (settleAt_attests st k)), h5, h6⟩

/-- A task's rule is its rule before the restatement where the rule still sends back the task the rule before the
queued read sent back; where it does not, the old rule rejoined the task (`oldRule_queue`). -/
theorem oldRule_of {st : Stepping} {j : Nat} {outT : Task} {m : List Effect} (h : AttestRule st j outT m)
    (hk : OldRejoinsWaiting st.s (st.s.tasks.getD j default) → RejoinsWaiting st.s (st.s.tasks.getD j default)) :
    OldAttestRule st j outT m := by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, -⟩ := h
  exact ⟨h1, fun hr => h2 (Or.imp_right (Or.imp_left hk) hr),
    fun a b => ⟨(h3 a b).1, oldMovedOn_of (h3 a b).2⟩, h4, h5, h6, h7⟩

/-- Every output of `settle_moves`' relation is an output of the relation before the restatement where the input does
not attest, or its tree lingers, or its rejoins are kept (`RejoinsKept`). Where the input attests, its tree does not
linger, and a task has its read queued or its stall told at a line with an attesting place, none is
(`old_refuses_queue`, `old_refuses_unread`, `old_refuses_stall`). -/
theorem oldMovesBody_of {st A : Stepping} (h : MovesBody st A)
    (hq : st.s.attests = true → st.s.lingers = false → RejoinsKept st) : OldMovesBody st A := by
  obtain ⟨h1, h2, h3, h4, m, hm, hall, hr⟩ := h
  exact ⟨h1, h2, h3, h4, m, hm, hall, fun ha hl =>
    ⟨fun j hj => oldRule_of ((hr ha hl).1 j hj) (hq ha hl j hj), oldChain_of (hr ha hl).2 (hq ha hl)⟩⟩

/-- Every output of `AttestationsSettled` is an output of it before the restatement where the input does not attest,
or its tree lingers, or its rejoins are kept. -/
theorem oldSettled_of {st A : Stepping} (h : AttestationsSettled st A)
    (hq : st.s.attests = true → st.s.lingers = false → RejoinsKept st) : OldSettled st A :=
  ⟨h.1, oldMovesBody_of h.2 hq⟩

/-! ### The queued read and the notices of a stall, where the two relations part -/

/-- A queueable read, or the verifying hold that takes precedence over it. -/
theorem step_queue {st : Stepping} {k : Nat} {X Y : Stepping} (h : SettleStep st k X Y)
    (hq : QueuesRead st.s (st.s.tasks.getD k default)) :
    Y = GateStepResult (st.s.tasks.getD k default) k X
      (queueAttestationRead X (roundsWritten (st.s.tasks.length + 1) st).s (st.s.tasks.getD k default)) := by
  unfold SettleStep at h
  dsimp only at h
  exact (h.2.2 (queues_not_rejoins hq) (queues_not_moves hq)).1 hq

/-- An unread stall notice, or the verifying hold that takes precedence over it. -/
theorem step_unread {st : Stepping} {k : Nat} {X Y : Stepping} (h : SettleStep st k X Y)
    (hu : TellsUnreadStalled st.s (st.s.tasks.getD k default)) :
    Y = GateStepResult (st.s.tasks.getD k default) k X (tellGateStalled X (st.s.tasks.getD k default)) := by
  unfold SettleStep at h
  dsimp only at h
  exact (h.2.2 (unread_not_rejoins hu) (unread_not_moves hu)).2.1 hu

/-- A work stall notice, or the verifying hold that takes precedence over it. -/
theorem step_stall {st : Stepping} {k : Nat} {X Y : Stepping} (h : SettleStep st k X Y)
    (hs : TellsWorkStalled st.s (st.s.tasks.getD k default)) :
    Y = GateStepResult (st.s.tasks.getD k default) k X (tellGateWorkStalled X (st.s.tasks.getD k default)) := by
  unfold SettleStep at h
  dsimp only at h
  exact (h.2.2 (stalls_not_rejoins hs) (stalls_not_moves hs)).2.2.1 hs

/-- Before the queued read, the settle rejoined that task, or left it where its line has no attesting place. -/
theorem oldStep_queue {st : Stepping} {k : Nat} {X Y : Stepping} (h : OldSettleStep st k X Y)
    (hq : QueuesRead st.s (st.s.tasks.getD k default)) :
    ((stepAt (st.s.tasks.getD k default) (firstAttesting (st.s.tasks.getD k default))).2 = true →
      Y = rejoinedFrom X k false) ∧
    ((stepAt (st.s.tasks.getD k default) (firstAttesting (st.s.tasks.getD k default))).2 = false → Y = X) := by
  unfold OldSettleStep at h
  dsimp only at h
  simpa only [decide_eq_false (fun hu => queues_not_rejoins hq (Rejoins.unjoined hu))] using
    h.1 (Or.inr (Or.inl (queues_old hq)))

/-- So it rejoined a task whose blocked work is now told, or left it where its line has no attesting place. -/
theorem oldStep_stall {st : Stepping} {k : Nat} {X Y : Stepping} (h : OldSettleStep st k X Y)
    (hs : TellsWorkStalled st.s (st.s.tasks.getD k default)) :
    ((stepAt (st.s.tasks.getD k default) (firstAttesting (st.s.tasks.getD k default))).2 = true →
      Y = rejoinedFrom X k false) ∧
    ((stepAt (st.s.tasks.getD k default) (firstAttesting (st.s.tasks.getD k default))).2 = false → Y = X) := by
  unfold OldSettleStep at h
  dsimp only at h
  simpa only [decide_eq_false (fun hu => stalls_not_rejoins hs (Rejoins.unjoined hu))] using
    h.1 (Or.inr (Or.inl (stalls_old hs)))

/-- And a task whose stall is told where no read of its head stands and none is queued. -/
theorem oldStep_unread {st : Stepping} {k : Nat} {X Y : Stepping} (h : OldSettleStep st k X Y)
    (hu : TellsUnreadStalled st.s (st.s.tasks.getD k default)) :
    ((stepAt (st.s.tasks.getD k default) (firstAttesting (st.s.tasks.getD k default))).2 = true →
      Y = rejoinedFrom X k false) ∧
    ((stepAt (st.s.tasks.getD k default) (firstAttesting (st.s.tasks.getD k default))).2 = false → Y = X) := by
  unfold OldSettleStep at h
  dsimp only at h
  simpa only [decide_eq_false (fun hj => unread_not_rejoins hu (Rejoins.unjoined hj))] using
    h.1 (Or.inr (Or.inl (unread_old hu)))

/-- Before the queued read, the rule sent that task back to its first attesting place and asked its join, where its
line has one. -/
theorem oldRule_queue {st : Stepping} {j : Nat} {outT : Task} {m : List Effect} (h : OldAttestRule st j outT m)
    (hq : QueuesRead st.s (st.s.tasks.getD j default))
    (hf : (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true) :
    (aTaskVerifies (settleAt st j).s.tasks = false →
      outT = Rejoined (st.s.tasks.getD j default) ∧ AsksJoin (st.s.tasks.getD j default) m) ∧
    (aTaskVerifies (settleAt st j).s.tasks = true → DoneOrSame (verifyingHeld (st.s.tasks.getD j default)) outT) :=
  h.2.1 (Or.inr (Or.inl (queues_old hq))) hf

/-- And so it did a task whose blocked work is now told. -/
theorem oldRule_stall {st : Stepping} {j : Nat} {outT : Task} {m : List Effect} (h : OldAttestRule st j outT m)
    (hs : TellsWorkStalled st.s (st.s.tasks.getD j default))
    (hf : (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true) :
    (aTaskVerifies (settleAt st j).s.tasks = false →
      outT = Rejoined (st.s.tasks.getD j default) ∧ AsksJoin (st.s.tasks.getD j default) m) ∧
    (aTaskVerifies (settleAt st j).s.tasks = true → DoneOrSame (verifyingHeld (st.s.tasks.getD j default)) outT) :=
  h.2.1 (Or.inr (Or.inl (stalls_old hs))) hf

/-- And so it did a task whose stall is told where no read of its head stands and none is queued. -/
theorem oldRule_unread {st : Stepping} {j : Nat} {outT : Task} {m : List Effect} (h : OldAttestRule st j outT m)
    (hu : TellsUnreadStalled st.s (st.s.tasks.getD j default))
    (hf : (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true) :
    (aTaskVerifies (settleAt st j).s.tasks = false →
      outT = Rejoined (st.s.tasks.getD j default) ∧ AsksJoin (st.s.tasks.getD j default) m) ∧
    (aTaskVerifies (settleAt st j).s.tasks = true → DoneOrSame (verifyingHeld (st.s.tasks.getD j default)) outT) :=
  h.2.1 (Or.inr (Or.inl (unread_old hu))) hf

/-- The rule before the queued read keeps as it was no task it sent back at a line with an attesting place: the
rejoined task waits for its join, the task kept for its attestation. -/
theorem oldRule_not_kept {st : Stepping} {j : Nat} {outT : Task} {m : List Effect} (h : OldAttestRule st j outT m)
    (hw : OldRejoinsWaiting st.s (st.s.tasks.getD j default))
    (hf : (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true)
    (hv : aTaskVerifies (settleAt st j).s.tasks = false)
    (hT : outT = st.s.tasks.getD j default) : False := by
  have e : Rejoined (st.s.tasks.getD j default) = st.s.tasks.getD j default :=
    ((h.2.1 (Or.inr (Or.inl hw)) hf).1 hv).1.symm.trans hT
  exact (show WaitJoin ≠ WaitAttestation by decide) ((congrArg (fun u : Task => u.wait) e).trans hw.2.1.2.1)

/-- The rule now keeps a task whose read is queued as it was (its eighth clause), so where its line has an attesting
place no task meets both rules. -/
theorem rules_queue_disjoint {st : Stepping} {j : Nat} {outT : Task} {m : List Effect}
    (h : AttestRule st j outT m) (h' : OldAttestRule st j outT m)
    (hq : QueuesRead st.s (st.s.tasks.getD j default))
    (hf : (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true)
    (hv : aTaskVerifies (settleAt st j).s.tasks = false) : False := by
  obtain ⟨-, -, -, -, -, -, -, h8, -⟩ := h
  exact oldRule_not_kept h' (queues_old hq) hf hv ((h8 hq).1 hv).1

/-- It keeps a task whose blocked work is told as it was too (its ninth clause). -/
theorem rules_stall_disjoint {st : Stepping} {j : Nat} {outT : Task} {m : List Effect}
    (h : AttestRule st j outT m) (h' : OldAttestRule st j outT m)
    (hs : TellsWorkStalled st.s (st.s.tasks.getD j default))
    (hf : (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true)
    (hv : aTaskVerifies (settleAt st j).s.tasks = false) : False := by
  obtain ⟨-, -, -, -, -, -, -, -, h9, -⟩ := h
  exact oldRule_not_kept h' (stalls_old hs) hf hv ((h9 hs).1 hv).1

/-- And a task whose stall is told where no read of its head stands and none is queued (its tenth clause). -/
theorem rules_unread_disjoint {st : Stepping} {j : Nat} {outT : Task} {m : List Effect}
    (h : AttestRule st j outT m) (h' : OldAttestRule st j outT m)
    (hu : TellsUnreadStalled st.s (st.s.tasks.getD j default))
    (hf : (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true)
    (hv : aTaskVerifies (settleAt st j).s.tasks = false) : False := by
  obtain ⟨-, -, -, -, -, -, -, -, -, h10⟩ := h
  exact oldRule_not_kept h' (unread_old hu) hf hv ((h10 hu).1 hv).1

/-- Where the input attests, its tree does not linger, and no output of task `j` meets both rules, the relation before
the restatement refuses every output of `settle_moves`' relation. -/
theorem old_refuses_of {st A : Stepping} {j : Nat} (h : MovesBody st A) (ha : st.s.attests = true)
    (hl : st.s.lingers = false) (hj : j < st.s.tasks.length)
    (hd : ∀ outT m, AttestRule st j outT m → OldAttestRule st j outT m → False) : ¬ OldMovesBody st A := by
  rintro ⟨-, -, -, -, m', hm', -, hr'⟩
  obtain ⟨-, -, -, -, m, hm, -, hr⟩ := h
  obtain rfl : m' = m := List.append_cancel_left (hm'.symm.trans hm)
  exact hd _ _ ((hr ha hl).1 j hj) ((hr' ha hl).1 j hj)

/-- So where the input attests, its tree does not linger, and a task has its read queued at a line with an attesting
place, the relation before the restatement refuses every output of `settle_moves`' relation: there
`oldMovesBody_of` needs `RejoinsKept`. -/
theorem old_refuses_queue {st A : Stepping} {j : Nat} (h : MovesBody st A) (ha : st.s.attests = true)
    (hl : st.s.lingers = false) (hj : j < st.s.tasks.length) (hq : QueuesRead st.s (st.s.tasks.getD j default))
    (hf : (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true)
    (hv : aTaskVerifies (settleAt st j).s.tasks = false) :
    ¬ OldMovesBody st A :=
  old_refuses_of h ha hl hj fun _ _ r r' => rules_queue_disjoint r r' hq hf hv

/-- And so it does where a task has its blocked work told at such a line. -/
theorem old_refuses_stall {st A : Stepping} {j : Nat} (h : MovesBody st A) (ha : st.s.attests = true)
    (hl : st.s.lingers = false) (hj : j < st.s.tasks.length)
    (hs : TellsWorkStalled st.s (st.s.tasks.getD j default))
    (hf : (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true)
    (hv : aTaskVerifies (settleAt st j).s.tasks = false) :
    ¬ OldMovesBody st A :=
  old_refuses_of h ha hl hj fun _ _ r r' => rules_stall_disjoint r r' hs hf hv

/-- And where a task has its stall told at such a line where no read of its head stands and none is queued. -/
theorem old_refuses_unread {st A : Stepping} {j : Nat} (h : MovesBody st A) (ha : st.s.attests = true)
    (hl : st.s.lingers = false) (hj : j < st.s.tasks.length)
    (hu : TellsUnreadStalled st.s (st.s.tasks.getD j default))
    (hf : (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true)
    (hv : aTaskVerifies (settleAt st j).s.tasks = false) :
    ¬ OldMovesBody st A :=
  old_refuses_of h ha hl hj fun _ _ r r' => rules_unread_disjoint r r' hu hf hv

/-- And where the tasks' ids are distinct, it refuses the copy's settle there. -/
theorem old_refuses_copy_queue {st : Stepping} {j : Nat} (hN : (st.s.tasks.map (·.id)).Nodup)
    (ha : st.s.attests = true) (hl : st.s.lingers = false) (hj : j < st.s.tasks.length)
    (hq : QueuesRead st.s (st.s.tasks.getD j default))
    (hf : (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true)
    (hv : aTaskVerifies (settleAt st j).s.tasks = false) :
    ¬ OldMovesBody st (settlePass st) :=
  old_refuses_queue (settle_moves st hN) ha hl hj hq hf hv

theorem old_refuses_copy_stall {st : Stepping} {j : Nat} (hN : (st.s.tasks.map (·.id)).Nodup)
    (ha : st.s.attests = true) (hl : st.s.lingers = false) (hj : j < st.s.tasks.length)
    (hs : TellsWorkStalled st.s (st.s.tasks.getD j default))
    (hf : (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true)
    (hv : aTaskVerifies (settleAt st j).s.tasks = false) :
    ¬ OldMovesBody st (settlePass st) :=
  old_refuses_stall (settle_moves st hN) ha hl hj hs hf hv

theorem old_refuses_copy_unread {st : Stepping} {j : Nat} (hN : (st.s.tasks.map (·.id)).Nodup)
    (ha : st.s.attests = true) (hl : st.s.lingers = false) (hj : j < st.s.tasks.length)
    (hu : TellsUnreadStalled st.s (st.s.tasks.getD j default))
    (hf : (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true)
    (hv : aTaskVerifies (settleAt st j).s.tasks = false) :
    ¬ OldMovesBody st (settlePass st) :=
  old_refuses_unread (settle_moves st hN) ha hl hj hu hf hv

/-! ## The end of a step, read whatever ids its effects took -/

theorem endsStep_unId {s : State} {t : Task} {l l' : List Effect} (h : l'.map unId = l.map unId)
    (he : EndsStep s t l) : EndsStep s t l' := by
  obtain ⟨f, hf, h1⟩ := he
  have hm : unId f ∈ l'.map unId := h ▸ List.mem_map.2 ⟨f, hf, rfl⟩
  obtain ⟨f', hf', hu⟩ := List.mem_map.1 hm
  have hk := congrArg Effect.kind hu
  have hs := congrArg Effect.step hu
  simp only [unId] at hk hs
  exact ⟨f', hf', by rw [hk, hs]; exact h1⟩

theorem endsStep_append {s : State} {t : Task} (l : List Effect) {l' : List Effect} (he : EndsStep s t l') :
    EndsStep s t (l ++ l') := by
  obtain ⟨f, hf, h1⟩ := he
  exact ⟨f, List.mem_append_right _ hf, h1⟩

/-! ## One task that moves on, under the old relation -/

/-- The phase-finished notice and the run's end of the move of task 0 of `st`, as `MovedStep` and `MovedOn` read them
on `settleAt st 0`. -/
abbrev ending0 (st : Stepping) : Notice × StepRecord :=
  endingOf (settleAt st 0).s (st.s.tasks.getD 0 default)
    (stepAt (st.s.tasks.getD 0 default) (st.s.tasks.getD 0 default).«at»).1.phase
    (stepRow st.s (st.s.tasks.getD 0 default))
    (entryRun (settleAt st 0).s.runs (st.s.tasks.getD 0 default).id (st.s.tasks.getD 0 default).«at»
      (stepAt (st.s.tasks.getD 0 default) (st.s.tasks.getD 0 default).«at»).1.role).1

/-- The report the move of task 0 of `st` carries. -/
abbrev carried0 (st : Stepping) : Handoff :=
  rowHandoff (stepAt (st.s.tasks.getD 0 default) (st.s.tasks.getD 0 default).«at»).1.phase
    (stepRow st.s (st.s.tasks.getD 0 default))

/-- An input with one task, running and waiting for attestation, that the rounds leave as it is and that moves on by
the rule where no merge's gate is read, on an attesting plan whose tree does not linger. -/
def OneMove (st : Stepping) : Prop :=
  st.s.attests = true ∧ st.s.lingers = false ∧ st.effects = [] ∧ st.s.tasks.length = 1 ∧
    finishedTasks st.s = st.s.tasks ∧
    (st.s.tasks.getD 0 default).state = TaskRunning ∧ (st.s.tasks.getD 0 default).wait = WaitAttestation ∧
    SettleAttest.MovesOn st.s (st.s.tasks.getD 0 default) ∧ ¬ GateRead (st.s.tasks.getD 0 default) ∧
    ¬ Rejoins st.s (st.s.tasks.getD 0 default) ∧
    (settleAt st 0).s.tasks.getD 0 default = st.s.tasks.getD 0 default

instance (st : Stepping) : Decidable (OneMove st) := by unfold OneMove; infer_instance

/-- Such an input keeps its rejoins: its one task moves on, so no rule sends it back. -/
theorem kept_of_one {st : Stepping} (h : OneMove st) : RejoinsKept st := by
  unfold RejoinsKept
  intro j hj hw
  obtain ⟨-, -, -, hlen, -, -, -, hmo, -⟩ := h
  obtain rfl : j = 0 := by omega
  exact absurd hw (moves_not_oldWaiting hmo)

/-- On such an input, an output is in the old relation where its task's move starts from a stepping `B` that
`AttestFrame` allows, the move from `B` meets `OldMovesFrom`, the output keeps the applied keys, `MovedAt` and the task
ids, and its effects end the task's step. -/
theorem one_move {st A B : Stepping} (hO : OneMove st) (hAF : AttestFrame (settleAt st 0) B)
    (hB : B.s.tasks.getD 0 default = { st.s.tasks.getD 0 default with wait := "" })
    (hMF : OldMovesFrom B 0 (carried0 st) (ending0 st).1 (ending0 st).2 A.s A.effects)
    (happ : A.s.applied = st.s.applied) (hmv : A.s.movedAt = st.s.movedAt)
    (hids : A.s.tasks.map (·.id) = st.s.tasks.map (·.id))
    (hends : EndsStep st.s (st.s.tasks.getD 0 default) A.effects) :
    OldMovesBody st A := by
  obtain ⟨ha, hl, he, hlen, hfin, hrun, hw, hmo, hng, hrej, hX⟩ := hO
  have hrej' : ¬ OldRejoins st.s (st.s.tasks.getD 0 default) := by
    rintro (c | c | c)
    · exact hrej (Rejoins.idle c)
    · exact moves_not_oldWaiting hmo c
    · exact hrej (Rejoins.unjoined c)
  have hlenA : A.s.tasks.length = 1 := by
    have := congrArg List.length hids
    simp only [List.length_map] at this
    omega
  have hstep : OldMovedStep st 0 (settleAt st 0) A := by
    unfold OldMovedStep
    dsimp only
    exact ⟨fun _ => ⟨B, hAF, hB, hMF⟩, fun h => absurd h hng⟩
  refine ⟨fun h => ?_, happ, hmv, hids, A.effects, by rw [he]; rfl, fun j => ?_, fun _ _ => ⟨fun j hj => ?_, ?_⟩⟩
  · rcases h with h | h
    · rw [ha] at h; cases h
    · rw [hl] at h; cases h
  · rcases j with _ | j
    · obtain ⟨f, hf, hk, ht, -⟩ := hends
      exact Or.inr (Or.inr (Or.inl ⟨Or.inl hw, Or.inr ⟨f, hf, Or.inl ⟨hk, ht⟩⟩⟩))
    · left
      have h1 : A.s.tasks.length ≤ j + 1 := by omega
      have h2 : st.s.tasks.length ≤ j + 1 := by omega
      simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none h1, List.getElem?_eq_none h2]
  · obtain rfl : j = 0 := by omega
    unfold OldAttestRule
    dsimp only
    refine ⟨fun h => absurd (hrun.symm.trans h) running_ne_passed', fun h => absurd h hrej', fun _ _ => ⟨hends, ?_⟩,
      fun _ h => absurd h hng, fun h => ?_, fun h => absurd (hrun.symm.trans h) running_ne_passed',
      fun _ _ => Or.inr (Or.inl hmo)⟩
    · unfold OldMovedOn
      dsimp only
      exact ⟨B, A.s, A.effects, hX, hAF, hB, hMF, ⟨[], by rw [he]; simp⟩, DoneOrSame.refl _⟩
    · rw [hfin, hrun] at h
      exact absurd h (by decide)
  · refine ⟨fun k => match k with | 0 => settleAt st 0 | _ + 1 => A, ?_, finishAttested_frame st,
      SettleAttest.finishAttested_tasks st, ?_, ?_, roundsFrame_finishAttested st⟩
    · show Keeps3 st.s (settleAt st 0).s
      exact finishRounds_inv (fun x => Keeps3 st.s x.s) (fun x hx => hx.trans (keeps3_finishPass x)) _ _
        (Keeps3.refl _)
    · rw [hfin, hlen]
    · intro k hk
      rw [hfin, hlen] at hk
      obtain rfl : k = 0 := by omega
      show OldSettleStep st 0 (settleAt st 0) A
      unfold OldSettleStep
      dsimp only
      exact ⟨fun h => absurd h hrej', fun _ => hstep, fun _ h => absurd hmo h⟩

/-! ## `soloCase`: a move past the last place -/

/-- The task of `soloCase`. -/
abbrev soloTask : Task := soloCase.s.tasks.getD 0 default

/-- The copy's pass of the settle of `soloCase`. -/
def soloOut : Stepping := settlePass soloCase

/-- What the copy writes: `x` past its one place, passed, its wait left; its phase-finished notice and the end of its
run, numbered 1 and 2; every other field as the input has it. -/
theorem soloOut_writes :
    soloOut.s = { soloCase.s with tasks := [{ soloTask with wait := "", state := TaskPassed }], lastEffect := 2 } ∧
      soloOut.«at» = soloCase.«at» ∧ soloOut.effects.map (·.id) = [1, 2] ∧
      soloOut.effects.map (·.kind) = [EffectNotice, EffectEndStep] := by
  decide +kernel

/-- The copy's output is in the relation. -/
theorem solo_copy : AttestationsSettled soloCase soloOut := copy_settled soloCase (by decide)

/-- `soloCase` is an input `OneMove` names: its one task moves on, where no gate is read. -/
theorem solo_one : OneMove soloCase := by decide +kernel

/-- And in the relation before the restatement: `soloCase` keeps its rejoins. -/
theorem old_solo_copy : OldSettled soloCase soloOut := oldSettled_of solo_copy fun _ _ => kept_of_one solo_one

/-- `x` past its one place, its wait left: passed (`b`) or done. -/
def soloMoved (b : Bool) : Task := { soloTask with wait := "", state := if b then TaskPassed else TaskDone }

/-- A stepping the move of `x` may start from under the old relation: `A`'s state but for its tasks and its Attests
`b`, which `AttestFrame` leaves free, and `settleAt soloCase 0`'s effects with the tells and reads `extra`, and its
time. -/
def soloB (A : Stepping) (b : Bool) (extra : List Effect) : Stepping :=
  { s := { A.s with tasks := [{ soloTask with wait := "" }], attests := b },
    effects := (settleAt soloCase 0).effects ++ extra, «at» := (settleAt soloCase 0).«at» }

/-- What `solo_moves` asks of an output of `soloCase`: the input's runs, owed tasks, applied keys and `MovedAt`; `x`
moved, passed or done; and the effects a move from `soloB A b extra` emits, whatever their ids. -/
def SoloShape (A : Stepping) (b : Bool) (extra : List Effect) : Prop :=
  A.s.runs = soloCase.s.runs ∧ A.s.owed = soloCase.s.owed ∧ A.s.applied = soloCase.s.applied ∧
    A.s.movedAt = soloCase.s.movedAt ∧ A.s.tasks = [soloMoved b] ∧
    (∀ f ∈ extra, f.kind = EffectTell ∨ f.kind = EffectReadInputs) ∧
    A.effects.map unId = ((settleAt soloCase 0).effects ++ extra ++ told (ending0 soloCase).1 ++
      [endStepOf (workedEnd (ending0 soloCase).2)]).map unId

instance (A : Stepping) (b : Bool) (extra : List Effect) : Decidable (SoloShape A b extra) := by
  unfold SoloShape; infer_instance

theorem solo_frame {A : Stepping} {b : Bool} {extra : List Effect} (h : SoloShape A b extra) :
    AttestFrame (settleAt soloCase 0) (soloB A b extra) := by
  obtain ⟨hr, ho, ha, hm, -, hx, -⟩ := h
  refine ⟨?_, ?_, ?_, ?_, ?_, extra, rfl, hx⟩
  · show A.s.runs = _
    rw [hr]
    decide +kernel
  · show A.s.owed = _
    rw [ho]
    decide +kernel
  · show A.s.applied = _
    rw [ha]
    decide +kernel
  · show A.s.movedAt = _
    rw [hm]
    decide +kernel
  · show [{ soloTask with wait := "" }].map (·.«at») = _
    decide +kernel

theorem solo_movesFrom {A : Stepping} {b : Bool} {extra : List Effect} (h : SoloShape A b extra) :
    OldMovesFrom (soloB A b extra) 0 (carried0 soloCase) (ending0 soloCase).1 (ending0 soloCase).2 A.s A.effects := by
  obtain ⟨-, ho, -, -, ht, -, he⟩ := h
  have hgt : ({ soloTask with wait := "" } : Task).«at» + 1 >
      Int64.ofNat ({ soloTask with wait := "" } : Task).line.length := by
    decide +kernel
  unfold OldMovesFrom
  dsimp only
  -- the solo task is owed nothing at its place, so its leaving withdraws nothing
  have hlv : leavingOwed (soloB A b extra).s.owed ((soloB A b extra).s.tasks.getD 0 default).id
      ((soloB A b extra).s.tasks.getD 0 default).«at» = [] := by
    show leavingOwed A.s.owed ({ soloTask with wait := "" } : Task).id ({ soloTask with wait := "" } : Task).«at» = []
    rw [ho]; decide +kernel
  have hfl : (soloB A b extra).s.owed.filter (fun o => !(o.task == ((soloB A b extra).s.tasks.getD 0 default).id &&
      o.place == ((soloB A b extra).s.tasks.getD 0 default).«at»)) = A.s.owed := by
    show A.s.owed.filter (fun o => !(o.task == ({ soloTask with wait := "" } : Task).id &&
      o.place == ({ soloTask with wait := "" } : Task).«at»)) = A.s.owed
    rw [ho]; decide +kernel
  refine ⟨fun _ => ⟨?_, rfl, rfl, hfl.symm, ?_⟩, fun h => absurd hgt h⟩
  · rw [ht]
    cases b <;> rfl
  · show Same A.effects ((soloB A b extra).effects ++ emitted (mootOf (soloB A b extra).s.issue Core.NoLongerWanted)
      (soloB A b extra).s.lastEffect (leavingOwed (soloB A b extra).s.owed ((soloB A b extra).s.tasks.getD 0 default).id
        ((soloB A b extra).s.tasks.getD 0 default).«at») ++ told (ending0 soloCase).1 ++
      [endStepOf (workedEnd (ending0 soloCase).2)])
    rw [hlv]
    simp only [emitted, List.append_nil]
    exact he

theorem solo_ends : EndsStep soloCase.s soloTask [endStepOf (workedEnd (ending0 soloCase).2)] := by
  decide +kernel

/-- Each output of the shape `SoloShape` is in the relation `settle_moves` stated before the restatement. -/
theorem solo_moves {A : Stepping} {b : Bool} {extra : List Effect} (h : SoloShape A b extra) :
    OldMovesBody soloCase A :=
  one_move solo_one (solo_frame h) rfl (solo_movesFrom h) h.2.2.1 h.2.2.2.1
    (by rw [h.2.2.2.2.1]; cases b <;> decide +kernel)
    (endsStep_unId h.2.2.2.2.2.2 (endsStep_append _ solo_ends))

/-- Each output of the shape `SoloShape` that keeps the fields `Kept` names is in `OldSettled`. -/
theorem solo_settled {A : Stepping} {b : Bool} {extra : List Effect} (h : SoloShape A b extra)
    (hK : SettleKeeps.Kept soloCase A) : OldSettled soloCase A :=
  ⟨hK, solo_moves h⟩

/-- The copy's output of `soloCase` with its state changed by `f`. -/
def soloWith (f : State → State) : Stepping := { soloOut with s := f soloOut.s }

/-- A pair of the record under `AttestationsSettled`: the old relation admits the copy's output and `A`, the two
differ in the part `f`, and the new relation refuses `A`. -/
theorem settled_pair {α : Type} {A : Stepping} {b : Bool} {extra : List Effect} (f : Stepping → α)
    (hS : SoloShape A b extra) (hK : SettleKeeps.Kept soloCase A) (h : f soloOut ≠ f A) :
    OldSettled soloCase soloOut ∧ OldSettled soloCase A ∧ f soloOut ≠ f A ∧ ¬ AttestationsSettled soloCase A :=
  ⟨old_solo_copy, solo_settled hS hK, h, settled_refused (by decide) f h⟩

/-- A pair of the record under `MovesBody`: the old relation admits the copy's output and `A`, the two differ in the
part `f`, and the new relation refuses `A`. -/
theorem moves_pair {α : Type} {A : Stepping} {b : Bool} {extra : List Effect} (f : Stepping → α)
    (hS : SoloShape A b extra) (h : f soloOut ≠ f A) :
    OldMovesBody soloCase soloOut ∧ OldMovesBody soloCase A ∧ f soloOut ≠ f A ∧ ¬ MovesBody soloCase A :=
  ⟨old_solo_copy.2, solo_moves hS, h, refused (by decide) f h⟩

/-! ### The fields `OldSettled` left free, which `AttestationsSettled` fixes

Each pair is the copy's output and that output with one field changed, both meeting `OldSettled soloCase` (so
`OldMovesBody soloCase` too), and the changed one refused by `AttestationsSettled soloCase`. doc.go:662-671 is the
settle of the attestations, and doc.go:557-561 the move of `x` past its last place. They write only `x`, passed, and
the phase-finished notice and the end of the run (doc.go:600-605). So each field below is the input's, and the State
section of doc.go names what each field is. -/

/-- Issue: doc.go:30, the issue's key. The settle writes no key. -/
theorem free_issue :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with issue := "other" }) ∧
      soloOut.s.issue ≠ (soloWith fun s => { s with issue := "other" }).s.issue ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with issue := "other" }) :=
  settled_pair (fun A => A.s.issue) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Tree: doc.go:30, the tree's root key. -/
theorem free_tree :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with tree := "other" }) ∧
      soloOut.s.tree ≠ (soloWith fun s => { s with tree := "other" }).s.tree ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with tree := "other" }) :=
  settled_pair (fun A => A.s.tree) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Owner: doc.go:31, the claim every notice of the issue's tasks is told to; doc.go:560-561 tell Owner the move. -/
theorem free_owner :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with owner := "other" }) ∧
      soloOut.s.owner ≠ (soloWith fun s => { s with owner := "other" }).s.owner ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with owner := "other" }) :=
  settled_pair (fun A => A.s.owner) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- MergerOwed: doc.go:33; only a merging place's entry writes it (doc.go:635-637). -/
theorem free_mergerOwed :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with mergerOwed := true }) ∧
      soloOut.s.mergerOwed ≠ (soloWith fun s => { s with mergerOwed := true }).s.mergerOwed ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with mergerOwed := true }) :=
  settled_pair (fun A => A.s.mergerOwed) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Receipts: doc.go:34-39, the merger's completions rule 17 took in verifying. -/
theorem free_receipts :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with receipts := [default] }) ∧
      soloOut.s.receipts ≠ (soloWith fun s => { s with receipts := [default] }).s.receipts ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with receipts := [default] }) :=
  settled_pair (fun A => A.s.receipts) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Attests: doc.go:40-41, the plan attests its tasks' inputs. -/
theorem free_attests :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with attests := false }) ∧
      soloOut.s.attests ≠ (soloWith fun s => { s with attests := false }).s.attests ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with attests := false }) :=
  settled_pair (fun A => A.s.attests) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Evidence: doc.go:42-46, the attestations task_attestations holds. -/
theorem free_evidence :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with evidence := [default] }) ∧
      soloOut.s.evidence ≠ (soloWith fun s => { s with evidence := [default] }).s.evidence ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with evidence := [default] }) :=
  settled_pair (fun A => A.s.evidence) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Told: doc.go:47-48, each message of an input's head already sent; it gains one only with its tell (doc.go:300-303,
593-595), and this settle tells nothing. -/
theorem free_told :
    OldSettled soloCase soloOut ∧
      OldSettled soloCase (soloWith fun s => { s with told := [{ kind := ToldInputHead, key := "k" }] }) ∧
      soloOut.s.told ≠ (soloWith fun s => { s with told := [{ kind := ToldInputHead, key := "k" }] }).s.told ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with told := [{ kind := ToldInputHead, key := "k" }] }) :=
  settled_pair (fun A => A.s.told) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- PullRequest: doc.go:51-61, the record's pull request of the event's task. -/
theorem free_pullRequest :
    OldSettled soloCase soloOut ∧
      OldSettled soloCase
        (soloWith fun s => { s with pullRequest := { (default : PullRequest) with state := PullRequestMerged } }) ∧
      soloOut.s.pullRequest ≠ (soloWith fun s =>
        { s with pullRequest := { (default : PullRequest) with state := PullRequestMerged } }).s.pullRequest ∧
      ¬ AttestationsSettled soloCase
        (soloWith fun s => { s with pullRequest := { (default : PullRequest) with state := PullRequestMerged } }) :=
  settled_pair (fun A => A.s.pullRequest) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Implementer: doc.go:62-64, the claim of that task's implementer. -/
theorem free_implementer :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with implementer := "other" }) ∧
      soloOut.s.implementer ≠ (soloWith fun s => { s with implementer := "other" }).s.implementer ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with implementer := "other" }) :=
  settled_pair (fun A => A.s.implementer) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Tasks: doc.go:558-559, "Past the last place T is done, or passed where Attests and T's line holds no merge". The
plan attests and `x`'s line holds no merge, so `x` is passed; the old relation, reading the Attests of a stepping
`AttestFrame` left free, also admitted `x` done. -/
theorem free_tasks :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with tasks := [soloMoved false] }) ∧
      soloOut.s.tasks ≠ (soloWith fun s => { s with tasks := [soloMoved false] }).s.tasks ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with tasks := [soloMoved false] }) :=
  settled_pair (fun A => A.s.tasks) (b := false) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Rows: doc.go:99-103; only an entry clears a row's completion (doc.go:613-620), and `x` enters no place. -/
theorem free_rows :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with rows := [] }) ∧
      soloOut.s.rows ≠ (soloWith fun s => { s with rows := [] }).s.rows ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with rows := [] }) :=
  settled_pair (fun A => A.s.rows) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- LastEffect: doc.go:16-18 and 119, the id of the last effect minted, here the end of the run's 2. -/
theorem free_lastEffect :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with lastEffect := 7 }) ∧
      soloOut.s.lastEffect ≠ (soloWith fun s => { s with lastEffect := 7 }).s.lastEffect ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with lastEffect := 7 }) :=
  settled_pair (fun A => A.s.lastEffect) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- PlanRoles: doc.go:120, the roles of the plan in force. -/
theorem free_planRoles :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with planRoles := ["other"] }) ∧
      soloOut.s.planRoles ≠ (soloWith fun s => { s with planRoles := ["other"] }).s.planRoles ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with planRoles := ["other"] }) :=
  settled_pair (fun A => A.s.planRoles) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- OwnArchitect: doc.go:162-163, the claim of the issue's own architect. -/
theorem free_ownArchitect :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with ownArchitect := "other" }) ∧
      soloOut.s.ownArchitect ≠ (soloWith fun s => { s with ownArchitect := "other" }).s.ownArchitect ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with ownArchitect := "other" }) :=
  settled_pair (fun A => A.s.ownArchitect) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- ChildrenWait: doc.go:164-166; only a move held on open children writes it (doc.go:653-660). -/
theorem free_childrenWait :
    OldSettled soloCase soloOut ∧
      OldSettled soloCase
        (soloWith fun s => { s with childrenWait := { (default : ChildrenWait) with owner := "x" } }) ∧
      soloOut.s.childrenWait ≠
        (soloWith fun s => { s with childrenWait := { (default : ChildrenWait) with owner := "x" } }).s.childrenWait ∧
      ¬ AttestationsSettled soloCase
        (soloWith fun s => { s with childrenWait := { (default : ChildrenWait) with owner := "x" } }) :=
  settled_pair (fun A => A.s.childrenWait) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- ChildrenWaitedAt: doc.go:167-168; only a move held on open children writes it (doc.go:658). -/
theorem free_childrenWaitedAt :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with childrenWaitedAt := 1 }) ∧
      soloOut.s.childrenWaitedAt ≠ (soloWith fun s => { s with childrenWaitedAt := 1 }).s.childrenWaitedAt ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with childrenWaitedAt := 1 }) :=
  settled_pair (fun A => A.s.childrenWaitedAt) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- OpenChildren: doc.go:169-171, the issue's open Dispatch children. -/
theorem free_openChildren :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with openChildren := [default] }) ∧
      soloOut.s.openChildren ≠ (soloWith fun s => { s with openChildren := [default] }).s.openChildren ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with openChildren := [default] }) :=
  settled_pair (fun A => A.s.openChildren) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Beneath: doc.go:172-173, the issues beneath it whose work has still to happen. -/
theorem free_beneath :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with beneath := ["c"] }) ∧
      soloOut.s.beneath ≠ (soloWith fun s => { s with beneath := ["c"] }).s.beneath ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with beneath := ["c"] }) :=
  settled_pair (fun A => A.s.beneath) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Resting: doc.go:174-176, the roots whose design-gate step rests on the issue's approval. -/
theorem free_resting :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with resting := [default] }) ∧
      soloOut.s.resting ≠ (soloWith fun s => { s with resting := [default] }).s.resting ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with resting := [default] }) :=
  settled_pair (fun A => A.s.resting) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Linked: doc.go:122-125; only a reviewer's start drops their decisions (doc.go:623). -/
theorem free_linked :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with linked := [default] }) ∧
      soloOut.s.linked ≠ (soloWith fun s => { s with linked := [default] }).s.linked ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with linked := [default] }) :=
  settled_pair (fun A => A.s.linked) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- CloseHeld: doc.go:126-128, a link of the issue's set holds its close. -/
theorem free_closeHeld :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with closeHeld := true }) ∧
      soloOut.s.closeHeld ≠ (soloWith fun s => { s with closeHeld := true }).s.closeHeld ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with closeHeld := true }) :=
  settled_pair (fun A => A.s.closeHeld) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Entries: doc.go:129-131, the highest entry the record holds for each role; an entry reads it (doc.go:620-621). -/
theorem free_entries :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with entries := [default] }) ∧
      soloOut.s.entries ≠ (soloWith fun s => { s with entries := [default] }).s.entries ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with entries := [default] }) :=
  settled_pair (fun A => A.s.entries) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- AgentWaiters: doc.go:108-113; only a busy agent's entry adds a waiter (doc.go:606-612). -/
theorem free_agentWaiters :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with agentWaiters := [default] }) ∧
      soloOut.s.agentWaiters ≠ (soloWith fun s => { s with agentWaiters := [default] }).s.agentWaiters ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with agentWaiters := [default] }) :=
  settled_pair (fun A => A.s.agentWaiters) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- RunningAgentsKnown: doc.go:114-118, a read that found none against a caller that gave no snapshot. -/
theorem free_runningAgentsKnown :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with runningAgentsKnown := true }) ∧
      soloOut.s.runningAgentsKnown ≠ (soloWith fun s => { s with runningAgentsKnown := true }).s.runningAgentsKnown ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with runningAgentsKnown := true }) :=
  settled_pair (fun A => A.s.runningAgentsKnown) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- RunningAgents: doc.go:114-118, the running-step snapshot, which each move updates inside the step. -/
theorem free_runningAgents :
    OldSettled soloCase soloOut ∧ OldSettled soloCase (soloWith fun s => { s with runningAgents := [default] }) ∧
      soloOut.s.runningAgents ≠ (soloWith fun s => { s with runningAgents := [default] }).s.runningAgents ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with runningAgents := [default] }) :=
  settled_pair (fun A => A.s.runningAgents) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- The copy's effects renumbered from 11: the same effects, other ids. -/
def renumbered : Stepping := { soloOut with effects := soloOut.effects.map fun f => { f with id := f.id + 10 } }

/-- Effects, their ids: doc.go:16-18, an effect's id is minted from the state, the next taking LastEffect+1. -/
theorem free_effects :
    OldSettled soloCase soloOut ∧ OldSettled soloCase renumbered ∧ soloOut.effects ≠ renumbered.effects ∧
      ¬ AttestationsSettled soloCase renumbered :=
  settled_pair (fun A => A.effects) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- An ancestry read of `x`, which is not passed, so no read is due. -/
def readOfX : Effect :=
  { (default : Effect) with
    kind := EffectReadInputs, inputs := { task := "x", attempt := 0, position := 1, entry := 0 } }

/-- The copy's output with that read emitted before its effects. -/
def readOut : Stepping :=
  { soloOut with effects := { readOfX with id := 1 } :: soloOut.effects.map fun f => { f with id := f.id + 1 } }

/-- Effects, what they are: doc.go:322-324 and 573-574 ask the ancestry read of a passed task once in a step, and
doc.go:662-671 emit nothing else here; the old relation admitted a read that is not due. -/
theorem free_effects_read :
    OldSettled soloCase soloOut ∧ OldSettled soloCase readOut ∧ soloOut.effects ≠ readOut.effects ∧
      ¬ AttestationsSettled soloCase readOut :=
  settled_pair (fun A => A.effects) (b := true) (extra := [readOfX]) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-! ### The fields `Kept` fixes, which `OldMovesBody` left free and `MovesBody` now fixes

Each pair meets `OldMovesBody soloCase`, the statement of `settle_moves` before the restatement, and the changed one
is refused by `MovesBody soloCase`, its statement now. No pass of a Settle writes these fields (doc.go:682-706); the
time is the event's (doc.go:15). -/

/-- The time: doc.go:15, the runner's time carried by each event and never read. -/
theorem free_at :
    OldMovesBody soloCase soloOut ∧ OldMovesBody soloCase { soloOut with «at» := 5 } ∧
      soloOut.«at» ≠ ({ soloOut with «at» := 5 } : Stepping).«at» ∧ ¬ MovesBody soloCase { soloOut with «at» := 5 } :=
  moves_pair (fun A => A.«at») (b := true) (extra := []) (by decide +kernel) (by decide +kernel)

/-- Generation: doc.go:30, the issue's run. -/
theorem free_generation :
    OldMovesBody soloCase soloOut ∧ OldMovesBody soloCase (soloWith fun s => { s with generation := 1 }) ∧
      soloOut.s.generation ≠ (soloWith fun s => { s with generation := 1 }).s.generation ∧
      ¬ MovesBody soloCase (soloWith fun s => { s with generation := 1 }) :=
  moves_pair (fun A => A.s.generation) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)

/-- Lingers: doc.go:32, the tree lingers; the settle of the attestations runs only where it does not (doc.go:662). -/
theorem free_lingers :
    OldMovesBody soloCase soloOut ∧ OldMovesBody soloCase (soloWith fun s => { s with lingers := true }) ∧
      soloOut.s.lingers ≠ (soloWith fun s => { s with lingers := true }).s.lingers ∧
      ¬ MovesBody soloCase (soloWith fun s => { s with lingers := true }) :=
  moves_pair (fun A => A.s.lingers) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)

/-- OutOfWorkflow: doc.go:49-50, the issue is out of the workflow. -/
theorem free_outOfWorkflow :
    OldMovesBody soloCase soloOut ∧ OldMovesBody soloCase (soloWith fun s => { s with outOfWorkflow := true }) ∧
      soloOut.s.outOfWorkflow ≠ (soloWith fun s => { s with outOfWorkflow := true }).s.outOfWorkflow ∧
      ¬ MovesBody soloCase (soloWith fun s => { s with outOfWorkflow := true }) :=
  moves_pair (fun A => A.s.outOfWorkflow) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)

/-- OpenRuns: doc.go:188-196; runs leave it only in a Settle's second pass (doc.go:685-694). -/
theorem free_openRuns :
    OldMovesBody soloCase soloOut ∧ OldMovesBody soloCase (soloWith fun s => { s with openRuns := [default] }) ∧
      soloOut.s.openRuns ≠ (soloWith fun s => { s with openRuns := [default] }).s.openRuns ∧
      ¬ MovesBody soloCase (soloWith fun s => { s with openRuns := [default] }) :=
  moves_pair (fun A => A.s.openRuns) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)

/-- TreeWaits: doc.go:197-199, the tree runs nothing yet for a cause other than its linger. -/
theorem free_treeWaits :
    OldMovesBody soloCase soloOut ∧ OldMovesBody soloCase (soloWith fun s => { s with treeWaits := true }) ∧
      soloOut.s.treeWaits ≠ (soloWith fun s => { s with treeWaits := true }).s.treeWaits ∧
      ¬ MovesBody soloCase (soloWith fun s => { s with treeWaits := true }) :=
  moves_pair (fun A => A.s.treeWaits) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)

/-- MergeCannotLand: doc.go:200-206, the issue's merge can no longer land in the tree. -/
theorem free_mergeCannotLand :
    OldMovesBody soloCase soloOut ∧ OldMovesBody soloCase (soloWith fun s => { s with mergeCannotLand := true }) ∧
      soloOut.s.mergeCannotLand ≠ (soloWith fun s => { s with mergeCannotLand := true }).s.mergeCannotLand ∧
      ¬ MovesBody soloCase (soloWith fun s => { s with mergeCannotLand := true }) :=
  moves_pair (fun A => A.s.mergeCannotLand) (b := true) (extra := []) (by decide +kernel) (by decide +kernel)

/-! ## `retroCase`: a move that enters a retro -/

/-- The implementer's retro, which stands after the line's last step. -/
def retroStep : LineStep := { (default : LineStep) with phase := Retro, role := Implementer }

/-- `soloCase` with a retro after `x`'s one step: the move enters the retro. -/
def retroCase : Stepping :=
  { soloCase with s.tasks := [{ dupTask with line := [dupStep, retroStep], wait := WaitAttestation }] }

/-- The task of `retroCase`. -/
abbrev retroTask : Task := retroCase.s.tasks.getD 0 default

/-- The copy's pass of the settle of `retroCase`: `x` enters its retro, a run of the implementer kept there and the task
owed. -/
def retroOut : Stepping := settlePass retroCase

/-- The copy's pass of the settle of `retroCase` with Beneath `["c"]`: `x` held for its children at its retro, no run
kept and nothing owed. The old relation fixed the output's Beneath to that of the stepping the move starts from, and
`AttestFrame` left that stepping's Beneath free, so it admitted this output for `retroCase`. -/
def holdOut : Stepping := settlePass { retroCase with s.beneath := ["c"] }

/-- `x` held for its children at its retro, its retro-held code told. -/
def holdTask : Task :=
  { retroTask with «at» := 2, wait := "", state := TaskHeldForChildren, retroHeldTold := [signOffChildInWorkflow] }

/-- The two outputs differ in the tasks, runs, owed tasks, Beneath, last effect id and effects, and in nothing else:
the copy owes the task and opens its wait before the phase-finished notice and the end of the run; the held move tells
the retro-held notice after the phase-finished one. -/
theorem holdOut_writes :
    retroOut.s.runs ≠ [] ∧ retroOut.s.owed ≠ [] ∧
      holdOut.s =
        { retroOut.s with tasks := [holdTask], runs := [], owed := [], beneath := ["c"], lastEffect := 3 } ∧
      retroOut.s.tasks = [{ retroTask with «at» := 2, wait := "" }] ∧ holdOut.«at» = retroOut.«at» ∧
      retroOut.effects.map (·.kind) = [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
      holdOut.effects.map (·.kind) = [EffectNotice, EffectNotice, EffectEndStep] := by
  decide +kernel

/-- The stepping the held move starts from under the old relation: `settleAt retroCase 0` with `x`'s wait left and
Beneath `["c"]`, which `AttestFrame` leaves free. -/
def retroB : Stepping :=
  { settleAt retroCase 0 with s.tasks := [{ retroTask with wait := "" }], s.beneath := ["c"] }

theorem retro_frame : AttestFrame (settleAt retroCase 0) retroB :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, [],
    (List.append_nil _).symm, by simp⟩

theorem retro_movesFrom :
    OldMovesFrom retroB 0 (carried0 retroCase) (ending0 retroCase).1 (ending0 retroCase).2 holdOut.s
      holdOut.effects := by
  unfold OldMovesFrom
  dsimp only
  refine ⟨fun h => absurd h (by decide +kernel), fun _ => ?_⟩
  unfold Entry
  dsimp only
  refine ⟨fun _ => ?_, fun h => absurd h (by decide +kernel), fun h => absurd h (by decide +kernel),
    fun h => absurd h (by decide +kernel), fun h => absurd h (by decide +kernel), fun h => absurd h (by decide +kernel),
    fun h => absurd h (by decide +kernel)⟩
  exact ⟨by decide +kernel, by decide +kernel⟩

/-- `retroCase` is an input `OneMove` names. -/
theorem retro_one : OneMove retroCase := by decide +kernel

theorem retro_settled : OldSettled retroCase holdOut :=
  ⟨by decide +kernel,
    one_move retro_one retro_frame rfl retro_movesFrom (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel)⟩

/-- Runs and Owed: doc.go:94-98 and 106-107. Entering the retro keeps a run of its role and claim at a new entry,
owes the task and Owed keeps it (doc.go:620-625); the move holds the start instead only where Beneath, Resting or
OpenChildren of the issue holds it (doc.go:642-652), and the input's three are empty. The old relation admitted the
held output, from a stepping whose Beneath `AttestFrame` left free (`retroB`); the new one refuses it. -/
theorem free_runs_owed :
    OldSettled retroCase retroOut ∧ OldSettled retroCase holdOut ∧
      retroOut.s.runs ≠ holdOut.s.runs ∧ retroOut.s.owed ≠ holdOut.s.owed ∧
      ¬ AttestationsSettled retroCase holdOut :=
  have hr : retroOut.s.runs ≠ holdOut.s.runs := by decide +kernel
  ⟨oldSettled_of (copy_settled retroCase (by decide)) (fun _ _ => kept_of_one retro_one), retro_settled, hr,
    by decide +kernel, settled_refused (by decide) (fun A => A.s.runs) hr⟩

/-- The relation before the restatement did not fix the settle: two outputs both in it, at one attesting input whose
tree does not linger, differ. -/
theorem old_moves_not_determined :
    ¬ ∀ st A A' : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
      OldMovesBody st A → OldMovesBody st A' → A = A' := fun h =>
  free_issue.2.2.1 (congrArg (fun A : Stepping => A.s.issue)
    (h soloCase _ _ (by decide) (by decide) (by decide) free_issue.1.2 free_issue.2.1.2))

/-! ## Controls: the relations and the shape check can fail at `soloCase`

The pairs above are not the work of a relation or a check that holds of everything. At `soloCase` the old relation
rejects the input left as it is (the rule asks the end of `x`'s step) and outputs that change the applied keys or
`MovedAt`; `SoloShape` rejects an output whose runs changed; and the new relation admits the copy's output
(`solo_copy`), so its refusals are not the work of a relation that holds of nothing. -/

/-- The old relation rejects `soloCase` left as it is, and outputs with other applied keys or another `MovedAt`. -/
theorem solo_rejects :
    ¬ OldMovesBody soloCase soloCase ∧ ¬ OldMovesBody soloCase (soloWith fun s => { s with applied := [default] }) ∧
      ¬ OldMovesBody soloCase (soloWith fun s => { s with movedAt := 1 }) := by
  refine ⟨?_, fun h => absurd h.2.1 (by decide +kernel), fun h => absurd h.2.2.1 (by decide +kernel)⟩
  rintro ⟨-, -, -, -, m, hm, -, hr⟩
  have hm' : m = [] := by
    have := congrArg List.length hm
    simp only [List.length_append] at this
    exact List.eq_nil_of_length_eq_zero (by omega)
  subst hm'
  obtain ⟨f, hf, -⟩ := (((hr rfl rfl).1 0 (by decide)).2.2.1 (by decide +kernel) (Or.inl (by decide +kernel))).1
  exact absurd hf (by simp)

/-- `SoloShape` rejects the copy's output with other runs. -/
theorem solo_shape_rejects : ¬ SoloShape (soloWith fun s => { s with runs := [default] }) true [] := by
  decide +kernel

/-! ## Axioms -/

/--
info: 'Workflow.SettleDetermined.settle_moves_determines' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settle_moves_determines
/--
info: 'Workflow.SettleDetermined.settle_moves_is_the_copy' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settle_moves_is_the_copy
/--
info: 'Workflow.SettleDetermined.settle_moves_iff' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settle_moves_iff
/--
info: 'Workflow.SettleDetermined.settled_determines' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settled_determines
/--
info: 'Workflow.SettleDetermined.settled_is_the_copy' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settled_is_the_copy
/--
info: 'Workflow.SettleDetermined.refused' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refused
/--
info: 'Workflow.SettleDetermined.settled_refused' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settled_refused
/--
info: 'Workflow.SettleDetermined.stamped_unId' does not depend on any axioms
-/
#guard_msgs in #print axioms stamped_unId
/--
info: 'Workflow.SettleDetermined.toldAt_unId' does not depend on any axioms
-/
#guard_msgs in #print axioms toldAt_unId
/--
info: 'Workflow.SettleDetermined.oldMovesFrom_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms oldMovesFrom_of
/--
info: 'Workflow.SettleDetermined.oldHeld_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms oldHeld_of
/--
info: 'Workflow.SettleDetermined.oldMovedStep_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms oldMovedStep_of
/--
info: 'Workflow.SettleDetermined.oldSettleStep_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms oldSettleStep_of
/--
info: 'Workflow.SettleDetermined.entry_attests' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms entry_attests
/--
info: 'Workflow.SettleDetermined.movesFrom_attests' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms movesFrom_attests
/--
info: 'Workflow.SettleDetermined.step_attests' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms step_attests
/--
info: 'Workflow.SettleDetermined.finished_length' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms finished_length
/--
info: 'Workflow.SettleDetermined.oldChain_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms oldChain_of
/--
info: 'Workflow.SettleDetermined.oldMovedOn_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms oldMovedOn_of
/--
info: 'Workflow.SettleDetermined.oldRule_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms oldRule_of
/--
info: 'Workflow.SettleDetermined.oldMovesBody_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms oldMovesBody_of
/--
info: 'Workflow.SettleDetermined.oldSettled_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms oldSettled_of
/--
info: 'Workflow.SettleDetermined.old_refuses_copy_queue' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms old_refuses_copy_queue
/--
info: 'Workflow.SettleDetermined.old_refuses_copy_stall' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms old_refuses_copy_stall
/--
info: 'Workflow.SettleDetermined.old_refuses_copy_unread' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms old_refuses_copy_unread
/--
info: 'Workflow.SettleDetermined.endsStep_unId' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms endsStep_unId
/--
info: 'Workflow.SettleDetermined.endsStep_append' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms endsStep_append
/--
info: 'Workflow.SettleDetermined.one_move' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms one_move
/--
info: 'Workflow.SettleDetermined.soloOut_writes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms soloOut_writes
/--
info: 'Workflow.SettleDetermined.solo_copy' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms solo_copy
/--
info: 'Workflow.SettleDetermined.old_solo_copy' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms old_solo_copy
/--
info: 'Workflow.SettleDetermined.solo_frame' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms solo_frame
/--
info: 'Workflow.SettleDetermined.solo_movesFrom' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms solo_movesFrom
/--
info: 'Workflow.SettleDetermined.solo_ends' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms solo_ends
/--
info: 'Workflow.SettleDetermined.solo_moves' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms solo_moves
/--
info: 'Workflow.SettleDetermined.solo_settled' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms solo_settled
/--
info: 'Workflow.SettleDetermined.settled_pair' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settled_pair
/--
info: 'Workflow.SettleDetermined.moves_pair' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms moves_pair
/--
info: 'Workflow.SettleDetermined.free_issue' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_issue
/--
info: 'Workflow.SettleDetermined.free_tree' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_tree
/--
info: 'Workflow.SettleDetermined.free_owner' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_owner
/--
info: 'Workflow.SettleDetermined.free_mergerOwed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_mergerOwed
/--
info: 'Workflow.SettleDetermined.free_receipts' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_receipts
/--
info: 'Workflow.SettleDetermined.free_attests' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_attests
/--
info: 'Workflow.SettleDetermined.free_evidence' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_evidence
/--
info: 'Workflow.SettleDetermined.free_told' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_told
/--
info: 'Workflow.SettleDetermined.free_pullRequest' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_pullRequest
/--
info: 'Workflow.SettleDetermined.free_implementer' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_implementer
/--
info: 'Workflow.SettleDetermined.free_tasks' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_tasks
/--
info: 'Workflow.SettleDetermined.free_rows' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_rows
/--
info: 'Workflow.SettleDetermined.free_lastEffect' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_lastEffect
/--
info: 'Workflow.SettleDetermined.free_planRoles' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_planRoles
/--
info: 'Workflow.SettleDetermined.free_ownArchitect' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_ownArchitect
/--
info: 'Workflow.SettleDetermined.free_childrenWait' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_childrenWait
/--
info: 'Workflow.SettleDetermined.free_childrenWaitedAt' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_childrenWaitedAt
/--
info: 'Workflow.SettleDetermined.free_openChildren' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_openChildren
/--
info: 'Workflow.SettleDetermined.free_beneath' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_beneath
/--
info: 'Workflow.SettleDetermined.free_resting' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_resting
/--
info: 'Workflow.SettleDetermined.free_linked' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_linked
/--
info: 'Workflow.SettleDetermined.free_closeHeld' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_closeHeld
/--
info: 'Workflow.SettleDetermined.free_entries' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_entries
/--
info: 'Workflow.SettleDetermined.free_agentWaiters' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_agentWaiters
/--
info: 'Workflow.SettleDetermined.free_runningAgentsKnown' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_runningAgentsKnown
/--
info: 'Workflow.SettleDetermined.free_runningAgents' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_runningAgents
/--
info: 'Workflow.SettleDetermined.free_effects' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_effects
/--
info: 'Workflow.SettleDetermined.free_effects_read' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_effects_read
/--
info: 'Workflow.SettleDetermined.free_at' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_at
/--
info: 'Workflow.SettleDetermined.free_generation' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_generation
/--
info: 'Workflow.SettleDetermined.free_lingers' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_lingers
/--
info: 'Workflow.SettleDetermined.free_outOfWorkflow' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_outOfWorkflow
/--
info: 'Workflow.SettleDetermined.free_openRuns' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_openRuns
/--
info: 'Workflow.SettleDetermined.free_treeWaits' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_treeWaits
/--
info: 'Workflow.SettleDetermined.free_mergeCannotLand' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_mergeCannotLand
/--
info: 'Workflow.SettleDetermined.holdOut_writes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms holdOut_writes
/--
info: 'Workflow.SettleDetermined.retro_frame' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms retro_frame
/--
info: 'Workflow.SettleDetermined.retro_movesFrom' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms retro_movesFrom
/--
info: 'Workflow.SettleDetermined.retro_settled' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms retro_settled
/--
info: 'Workflow.SettleDetermined.free_runs_owed' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_runs_owed
/--
info: 'Workflow.SettleDetermined.old_moves_not_determined' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms old_moves_not_determined
/--
info: 'Workflow.SettleDetermined.solo_rejects' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms solo_rejects
/--
info: 'Workflow.SettleDetermined.solo_shape_rejects' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms solo_shape_rejects

end Workflow.SettleDetermined
