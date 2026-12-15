import Cores.Acceptance.Settle.Common

/-!
# Does the settle rule fix the settle? (INFRA-6532)

`Workflow.settle_moves` states a relation between the settle's input `st` and its output: `MovesBody st out`
(`Acceptance.Settle.MovesBody`, which `Acceptance.Settle.settleMovesFor_copy` checks is the statement word for word).
`settle_passes` reads its first pass as `AttestationsSettled st out`, which is `SettleKeeps.Kept st out ∧ MovesBody st
out`. Were either relation to fix its output, it could stand in for the copy's `settleAttestations` with no loss.

It does not. On an attesting plan whose tree does not linger, both relations admit outputs the copy never gives
(`settle_moves_not_determined`, `settled_not_determined`, `settle_moves_not_the_copy`). They fix the output where
the plan does not attest or the tree lingers (`idle_fixes`). Elsewhere every output keeps the input's applied keys,
`MovedAt` and task ids (`moves_fixes`), and under `AttestationsSettled` also the time and the six state fields `Kept`
names (`settled_fixes`). Each other part of `Stepping` is free, and a kernel-checked pair shows each one: 29 state
fields and the effects under `AttestationsSettled`, and also the time and those six fields under `MovesBody`.

- `soloCase` (ProofsSettle.lean) has one task `x` that waits for attestation at its one place, its implementer row
  completed. The copy moves `x` past that place, passed, and emits its phase-finished notice and the end of its run
  (`soloOut`, `soloOut_writes`). Each `free_<field>` gives the copy's output and that output with the one field
  changed, both in the relation, and shows they differ in that field: 27 state fields and the effects (`free_effects`,
  ids; `free_effects_read`, a read the rule does not ask for) under `AttestationsSettled`, and the time and the six
  `Kept` state fields under `MovesBody` only.
- `retroCase` is `soloCase` with a retro after `x`'s one step. The copy enters the retro: it keeps a run of the
  implementer there and owes the task. `free_runs_owed` gives the copy's output and `holdOut`, `x` held for its
  children at the retro with no run kept and nothing owed, both under `AttestationsSettled`. They differ in the tasks,
  runs, owed tasks, Beneath, last effect id and effects (`holdOut_writes`).

Why the fields are free. In `MovedStep` the stepping `B` that a move starts from is tied to the stepping before it only
by `AttestFrame`: runs, owed, applied, `MovedAt`, each task's place, and effects that are tells and reads. Past the last
place, `MovesFrom` fixes only the output's tasks, runs, rows and owed (from `B`) and its effects up to their ids, and
the task's state reads `B`'s Attests (`doneState`). An `Entry` chooses its case on `B`'s Beneath, Resting,
OpenChildren, ChildrenWait, PullRequest and CloseHeld. Nothing in a move ties the output's time to the input's.
`AttestFrame` and `RoundsWrite` admit tells and reads the rule does not ask for.

The relation is left as it is: Main decides the restatement.
-/

namespace Workflow.SettleDetermined

open Workflow SettleFrame SettleAttest SettlePasses Acceptance.Settle

instance (a b : Stepping) : Decidable (SettleKeeps.Kept a b) := by unfold SettleKeeps.Kept; infer_instance

/-! ## What the relations do fix -/

/-- Where the plan does not attest or the tree lingers, the relation fixes its output: each output is the input. -/
theorem idle_fixes {st A A' : Stepping} (h : st.s.attests = false ∨ st.s.lingers = true) (hA : MovesBody st A)
    (hA' : MovesBody st A') : A = A' :=
  (hA.1 h).trans (hA'.1 h).symm

/-- Every two outputs of the relation have the same applied keys, `MovedAt` and task ids: the input's. -/
theorem moves_fixes {st A A' : Stepping} (hA : MovesBody st A) (hA' : MovesBody st A') :
    A.s.applied = A'.s.applied ∧ A.s.movedAt = A'.s.movedAt ∧ A.s.tasks.map (·.id) = A'.s.tasks.map (·.id) :=
  ⟨hA.2.1.trans hA'.2.1.symm, hA.2.2.1.trans hA'.2.2.1.symm, hA.2.2.2.1.trans hA'.2.2.2.1.symm⟩

/-- `AttestationsSettled` also fixes the fields `Kept` names: the time, `OpenRuns`, Generation, Lingers,
MergeCannotLand, OutOfWorkflow and TreeWaits, each the input's. -/
theorem settled_fixes {st A A' : Stepping} (hA : AttestationsSettled st A) (hA' : AttestationsSettled st A') :
    A.«at» = A'.«at» ∧ A.s.openRuns = A'.s.openRuns ∧ A.s.generation = A'.s.generation ∧
      A.s.lingers = A'.s.lingers ∧ A.s.mergeCannotLand = A'.s.mergeCannotLand ∧
      A.s.outOfWorkflow = A'.s.outOfWorkflow ∧ A.s.treeWaits = A'.s.treeWaits := by
  obtain ⟨⟨a1, a2, a3, a4, a5, a6, a7⟩, -⟩ := hA
  obtain ⟨⟨b1, b2, b3, b4, b5, b6, b7⟩, -⟩ := hA'
  exact ⟨a1.trans b1.symm, a2.trans b2.symm, a3.trans b3.symm, a4.trans b4.symm, a5.trans b5.symm,
    a6.trans b6.symm, a7.trans b7.symm⟩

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

/-! ## One task that moves on -/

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
    ¬ (RejoinsIdle st.s (st.s.tasks.getD 0 default) ∨ RejoinsWaiting st.s (st.s.tasks.getD 0 default)) ∧
    (settleAt st 0).s.tasks.getD 0 default = st.s.tasks.getD 0 default

instance (st : Stepping) : Decidable (OneMove st) := by unfold OneMove; infer_instance

/-- On such an input, an output is in the relation where its task's move starts from a stepping `B` that
`AttestFrame` allows, the move from `B` meets `MovesFrom`, the output keeps the applied keys, `MovedAt` and the task
ids, and its effects end the task's step. -/
theorem one_move {st A B : Stepping} (hO : OneMove st) (hAF : AttestFrame (settleAt st 0) B)
    (hB : B.s.tasks.getD 0 default = { st.s.tasks.getD 0 default with wait := "" })
    (hMF : MovesFrom B 0 (carried0 st) (ending0 st).1 (ending0 st).2 A.s A.effects)
    (happ : A.s.applied = st.s.applied) (hmv : A.s.movedAt = st.s.movedAt)
    (hids : A.s.tasks.map (·.id) = st.s.tasks.map (·.id))
    (hends : EndsStep st.s (st.s.tasks.getD 0 default) A.effects) :
    MovesBody st A := by
  obtain ⟨ha, hl, he, hlen, hfin, hrun, hw, hmo, hng, hrej, hX⟩ := hO
  have hlenA : A.s.tasks.length = 1 := by
    have := congrArg List.length hids
    simp only [List.length_map] at this
    omega
  have hstep : MovedStep st 0 (settleAt st 0) A := by
    unfold MovedStep
    dsimp only
    exact ⟨fun _ => ⟨B, hAF, hB, hMF⟩, fun h => absurd h hng⟩
  refine ⟨fun h => ?_, happ, hmv, hids, A.effects, by rw [he]; rfl, fun j => ?_, fun _ _ => ⟨fun j hj => ?_, ?_⟩⟩
  · rcases h with h | h
    · rw [ha] at h; cases h
    · rw [hl] at h; cases h
  · rcases j with _ | j
    · obtain ⟨f, hf, hk, ht, -⟩ := hends
      exact Or.inr (Or.inr ⟨Or.inl hw, Or.inr ⟨f, hf, Or.inl ⟨hk, ht⟩⟩⟩)
    · left
      have h1 : A.s.tasks.length ≤ j + 1 := by omega
      have h2 : st.s.tasks.length ≤ j + 1 := by omega
      simp [List.getD_eq_getElem?_getD, List.getElem?_eq_none h1, List.getElem?_eq_none h2]
  · obtain rfl : j = 0 := by omega
    unfold AttestRule
    dsimp only
    refine ⟨fun h => absurd (hrun.symm.trans h) running_ne_passed', fun h => absurd h hrej, fun _ _ => ⟨hends, ?_⟩,
      fun _ h => absurd h hng, fun h => ?_, fun h => absurd (hrun.symm.trans h) running_ne_passed',
      fun _ _ => Or.inr (Or.inl hmo)⟩
    · unfold MovedOn
      dsimp only
      exact ⟨B, A.s, A.effects, hX, hAF, hB, hMF, ⟨[], by rw [he]; simp⟩, DoneOrSame.refl _⟩
    · rw [hfin, hrun] at h
      exact absurd h (by decide)
  · refine ⟨fun k => match k with | 0 => settleAt st 0 | _ + 1 => A, ?_, finishAttested_frame st,
      SettleAttest.finishAttested_tasks st, ?_, ?_, roundsWrite_finishAttested st⟩
    · show Keeps3 st.s (settleAt st 0).s
      exact finishRounds_inv (fun x => Keeps3 st.s x.s) (fun x hx => hx.trans (keeps3_finishPass x)) _ _
        (Keeps3.refl _)
    · rw [hfin, hlen]
    · intro k hk
      rw [hfin, hlen] at hk
      obtain rfl : k = 0 := by omega
      show SettleStep st 0 (settleAt st 0) A
      unfold SettleStep
      dsimp only
      exact ⟨fun h => absurd h hrej, fun _ => hstep, fun _ h => absurd hmo h⟩

/-! ## `soloCase`: a move past the last place -/

/-- The task of `soloCase`. -/
abbrev soloTask : Task := soloCase.s.tasks.getD 0 default

/-- The copy's settle of `soloCase`. -/
def soloOut : Stepping := settleAttestations soloCase

/-- What the copy writes: `x` past its one place, passed, its wait left; its phase-finished notice and the end of its
run, numbered 1 and 2; every other field as the input has it. -/
theorem soloOut_writes :
    soloOut.s = { soloCase.s with tasks := [{ soloTask with wait := "", state := TaskPassed }], lastEffect := 2 } ∧
      soloOut.«at» = soloCase.«at» ∧ soloOut.effects.map (·.id) = [1, 2] ∧
      soloOut.effects.map (·.kind) = [EffectNotice, EffectEndStep] := by
  decide +kernel

/-- The copy's output is in the relation. -/
theorem solo_copy : AttestationsSettled soloCase soloOut := copy_settled soloCase (by decide)

/-- `x` past its one place, its wait left: passed (`b`) or done. -/
def soloMoved (b : Bool) : Task := { soloTask with wait := "", state := if b then TaskPassed else TaskDone }

/-- A stepping the move of `x` may start from: `A`'s state but for its tasks and its Attests `b`, which `AttestFrame`
leaves free, and `settleAt soloCase 0`'s effects with the tells and reads `extra`, and its time. -/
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
    MovesFrom (soloB A b extra) 0 (carried0 soloCase) (ending0 soloCase).1 (ending0 soloCase).2 A.s A.effects := by
  obtain ⟨-, -, -, -, ht, -, he⟩ := h
  have hgt : ({ soloTask with wait := "" } : Task).«at» + 1 >
      Int64.ofNat ({ soloTask with wait := "" } : Task).line.length := by
    decide +kernel
  unfold MovesFrom
  dsimp only
  refine ⟨fun _ => ⟨?_, rfl, rfl, rfl, he⟩, fun h => absurd hgt h⟩
  rw [ht]
  cases b <;> rfl

theorem solo_ends : EndsStep soloCase.s soloTask [endStepOf (workedEnd (ending0 soloCase).2)] := by
  decide +kernel

/-- Each output of the shape `SoloShape` is in the relation `settle_moves` states. -/
theorem solo_moves {A : Stepping} {b : Bool} {extra : List Effect} (h : SoloShape A b extra) :
    MovesBody soloCase A :=
  one_move (by decide +kernel) (solo_frame h) rfl (solo_movesFrom h) h.2.2.1 h.2.2.2.1
    (by rw [h.2.2.2.2.1]; cases b <;> decide +kernel)
    (endsStep_unId h.2.2.2.2.2.2 (endsStep_append _ solo_ends))

/-- Each output of the shape `SoloShape` that keeps the fields `Kept` names is in `AttestationsSettled`. -/
theorem solo_settled {A : Stepping} {b : Bool} {extra : List Effect} (h : SoloShape A b extra)
    (hK : SettleKeeps.Kept soloCase A) : AttestationsSettled soloCase A :=
  ⟨hK, solo_moves h⟩

/-- The copy's output of `soloCase` with its state changed by `f`. -/
def soloWith (f : State → State) : Stepping := { soloOut with s := f soloOut.s }

/-! ### The fields `AttestationsSettled` leaves free

Each pair is the copy's output and that output with one field changed, both meeting `AttestationsSettled soloCase`
(so `MovesBody soloCase` too). doc.go:662-671 is the settle of the attestations, and doc.go:557-561 the move of `x`
past its last place. They write only `x`, passed, and the phase-finished notice and the end of the run (doc.go:600-605).
So each field below should be the input's, and the State section of doc.go names what each field is. -/

/-- Issue: doc.go:30, the issue's key. The settle writes no key. -/
theorem free_issue :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with issue := "other" }) ∧
      soloOut.s.issue ≠ (soloWith fun s => { s with issue := "other" }).s.issue :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- Tree: doc.go:30, the tree's root key. -/
theorem free_tree :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with tree := "other" }) ∧
      soloOut.s.tree ≠ (soloWith fun s => { s with tree := "other" }).s.tree :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- Owner: doc.go:31, the claim every notice of the issue's tasks is told to; doc.go:560-561 tell Owner the move. -/
theorem free_owner :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with owner := "other" }) ∧
      soloOut.s.owner ≠ (soloWith fun s => { s with owner := "other" }).s.owner :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- MergerOwed: doc.go:33; only a merging place's entry writes it (doc.go:635-637). -/
theorem free_mergerOwed :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with mergerOwed := true }) ∧
      soloOut.s.mergerOwed ≠ (soloWith fun s => { s with mergerOwed := true }).s.mergerOwed :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- Receipts: doc.go:34-39, the merger's completions rule 17 took in verifying. -/
theorem free_receipts :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with receipts := [default] }) ∧
      soloOut.s.receipts ≠ (soloWith fun s => { s with receipts := [default] }).s.receipts :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- Attests: doc.go:40-41, the plan attests its tasks' inputs. -/
theorem free_attests :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with attests := false }) ∧
      soloOut.s.attests ≠ (soloWith fun s => { s with attests := false }).s.attests :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- Evidence: doc.go:42-46, the attestations task_attestations holds. -/
theorem free_evidence :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with evidence := [default] }) ∧
      soloOut.s.evidence ≠ (soloWith fun s => { s with evidence := [default] }).s.evidence :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- Told: doc.go:47-48, each message of an input's head already sent; it gains one only with its tell (doc.go:300-303,
593-595), and this settle tells nothing. -/
theorem free_told :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with told := [{ kind := ToldInputHead, key := "k" }] }) ∧
      soloOut.s.told ≠ (soloWith fun s => { s with told := [{ kind := ToldInputHead, key := "k" }] }).s.told :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- PullRequest: doc.go:51-61, the record's pull request of the event's task. -/
theorem free_pullRequest :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase
        (soloWith fun s => { s with pullRequest := { (default : PullRequest) with state := PullRequestMerged } }) ∧
      soloOut.s.pullRequest ≠ (soloWith fun s =>
        { s with pullRequest := { (default : PullRequest) with state := PullRequestMerged } }).s.pullRequest :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- Implementer: doc.go:62-64, the claim of that task's implementer. -/
theorem free_implementer :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with implementer := "other" }) ∧
      soloOut.s.implementer ≠ (soloWith fun s => { s with implementer := "other" }).s.implementer :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- Tasks: doc.go:558-559, "Past the last place T is done, or passed where Attests and T's line holds no merge". The
plan attests and `x`'s line holds no merge, so `x` is passed; the relation also admits `x` done. -/
theorem free_tasks :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with tasks := [soloMoved false] }) ∧
      soloOut.s.tasks ≠ (soloWith fun s => { s with tasks := [soloMoved false] }).s.tasks :=
  ⟨solo_copy, solo_settled (b := false) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- Rows: doc.go:99-103; only an entry clears a row's completion (doc.go:613-620), and `x` enters no place. -/
theorem free_rows :
    AttestationsSettled soloCase soloOut ∧ AttestationsSettled soloCase (soloWith fun s => { s with rows := [] }) ∧
      soloOut.s.rows ≠ (soloWith fun s => { s with rows := [] }).s.rows :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- LastEffect: doc.go:16-18 and 119, the id of the last effect minted, here the end of the run's 2. -/
theorem free_lastEffect :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with lastEffect := 7 }) ∧
      soloOut.s.lastEffect ≠ (soloWith fun s => { s with lastEffect := 7 }).s.lastEffect :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- PlanRoles: doc.go:120, the roles of the plan in force. -/
theorem free_planRoles :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with planRoles := ["other"] }) ∧
      soloOut.s.planRoles ≠ (soloWith fun s => { s with planRoles := ["other"] }).s.planRoles :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- OwnArchitect: doc.go:162-163, the claim of the issue's own architect. -/
theorem free_ownArchitect :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with ownArchitect := "other" }) ∧
      soloOut.s.ownArchitect ≠ (soloWith fun s => { s with ownArchitect := "other" }).s.ownArchitect :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- ChildrenWait: doc.go:164-166; only a move held on open children writes it (doc.go:653-660). -/
theorem free_childrenWait :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase
        (soloWith fun s => { s with childrenWait := { (default : ChildrenWait) with owner := "x" } }) ∧
      soloOut.s.childrenWait ≠
        (soloWith fun s => { s with childrenWait := { (default : ChildrenWait) with owner := "x" } }).s.childrenWait :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- ChildrenWaitedAt: doc.go:167-168; only a move held on open children writes it (doc.go:658). -/
theorem free_childrenWaitedAt :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with childrenWaitedAt := 1 }) ∧
      soloOut.s.childrenWaitedAt ≠ (soloWith fun s => { s with childrenWaitedAt := 1 }).s.childrenWaitedAt :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- OpenChildren: doc.go:169-171, the issue's open Dispatch children. -/
theorem free_openChildren :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with openChildren := [default] }) ∧
      soloOut.s.openChildren ≠ (soloWith fun s => { s with openChildren := [default] }).s.openChildren :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- Beneath: doc.go:172-173, the issues beneath it whose work has still to happen. -/
theorem free_beneath :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with beneath := ["c"] }) ∧
      soloOut.s.beneath ≠ (soloWith fun s => { s with beneath := ["c"] }).s.beneath :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- Resting: doc.go:174-176, the roots whose design-gate step rests on the issue's approval. -/
theorem free_resting :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with resting := [default] }) ∧
      soloOut.s.resting ≠ (soloWith fun s => { s with resting := [default] }).s.resting :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- RoundCap: doc.go:121, the engine's review round cap. -/
theorem free_roundCap :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with roundCap := 1 }) ∧
      soloOut.s.roundCap ≠ (soloWith fun s => { s with roundCap := 1 }).s.roundCap :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- Linked: doc.go:122-125; only a reviewer's start drops their decisions (doc.go:623). -/
theorem free_linked :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with linked := [default] }) ∧
      soloOut.s.linked ≠ (soloWith fun s => { s with linked := [default] }).s.linked :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- CloseHeld: doc.go:126-128, a link of the issue's set holds its close. -/
theorem free_closeHeld :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with closeHeld := true }) ∧
      soloOut.s.closeHeld ≠ (soloWith fun s => { s with closeHeld := true }).s.closeHeld :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- Entries: doc.go:129-131, the highest entry the record holds for each role; an entry reads it (doc.go:620-621). -/
theorem free_entries :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with entries := [default] }) ∧
      soloOut.s.entries ≠ (soloWith fun s => { s with entries := [default] }).s.entries :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- AgentWaiters: doc.go:108-113; only a busy agent's entry adds a waiter (doc.go:606-612). -/
theorem free_agentWaiters :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with agentWaiters := [default] }) ∧
      soloOut.s.agentWaiters ≠ (soloWith fun s => { s with agentWaiters := [default] }).s.agentWaiters :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- RunningAgentsKnown: doc.go:114-118, a read that found none against a caller that gave no snapshot. -/
theorem free_runningAgentsKnown :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with runningAgentsKnown := true }) ∧
      soloOut.s.runningAgentsKnown ≠ (soloWith fun s => { s with runningAgentsKnown := true }).s.runningAgentsKnown :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- RunningAgents: doc.go:114-118, the running-step snapshot, which each move updates inside the step. -/
theorem free_runningAgents :
    AttestationsSettled soloCase soloOut ∧
      AttestationsSettled soloCase (soloWith fun s => { s with runningAgents := [default] }) ∧
      soloOut.s.runningAgents ≠ (soloWith fun s => { s with runningAgents := [default] }).s.runningAgents :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- The copy's effects renumbered from 11: the same effects, other ids. -/
def renumbered : Stepping := { soloOut with effects := soloOut.effects.map fun f => { f with id := f.id + 10 } }

/-- Effects, their ids: doc.go:16-18, an effect's id is minted from the state, the next taking LastEffect+1. -/
theorem free_effects :
    AttestationsSettled soloCase soloOut ∧ AttestationsSettled soloCase renumbered ∧
      soloOut.effects ≠ renumbered.effects :=
  ⟨solo_copy, solo_settled (b := true) (extra := []) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-- An ancestry read of `x`, which is not passed, so no read is due. -/
def readOfX : Effect :=
  { (default : Effect) with
    kind := EffectReadInputs, inputs := { task := "x", attempt := 0, position := 1, entry := 0 } }

/-- The copy's output with that read emitted before its effects. -/
def readOut : Stepping :=
  { soloOut with effects := { readOfX with id := 1 } :: soloOut.effects.map fun f => { f with id := f.id + 1 } }

/-- Effects, what they are: doc.go:322-324 and 573-574 ask the ancestry read of a passed task once in a step, and
doc.go:662-671 emit nothing else here; the relation admits a read that is not due. -/
theorem free_effects_read :
    AttestationsSettled soloCase soloOut ∧ AttestationsSettled soloCase readOut ∧ soloOut.effects ≠ readOut.effects :=
  ⟨solo_copy, solo_settled (b := true) (extra := [readOfX]) (by decide +kernel) (by decide +kernel), by decide +kernel⟩

/-! ### The fields `Kept` fixes, which `MovesBody` leaves free

Each pair meets `MovesBody soloCase`, the statement of `settle_moves`. The changed output does not meet
`AttestationsSettled`, whose `Kept` fixes the field. No pass of a Settle writes these fields (doc.go:682-706); the
time is the event's (doc.go:15). -/

/-- The time: doc.go:15, the runner's time carried by each event and never read. -/
theorem free_at :
    MovesBody soloCase soloOut ∧ MovesBody soloCase { soloOut with «at» := 5 } ∧
      soloOut.«at» ≠ ({ soloOut with «at» := 5 } : Stepping).«at» ∧
      ¬ AttestationsSettled soloCase { soloOut with «at» := 5 } :=
  ⟨moves_of_settled solo_copy, solo_moves (b := true) (extra := []) (by decide +kernel), by decide +kernel,
    fun h => absurd h.1 (by decide +kernel)⟩

/-- Generation: doc.go:30, the issue's run. -/
theorem free_generation :
    MovesBody soloCase soloOut ∧ MovesBody soloCase (soloWith fun s => { s with generation := 1 }) ∧
      soloOut.s.generation ≠ (soloWith fun s => { s with generation := 1 }).s.generation ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with generation := 1 }) :=
  ⟨moves_of_settled solo_copy, solo_moves (b := true) (extra := []) (by decide +kernel), by decide +kernel,
    fun h => absurd h.1 (by decide +kernel)⟩

/-- Lingers: doc.go:32, the tree lingers; the settle of the attestations runs only where it does not (doc.go:662). -/
theorem free_lingers :
    MovesBody soloCase soloOut ∧ MovesBody soloCase (soloWith fun s => { s with lingers := true }) ∧
      soloOut.s.lingers ≠ (soloWith fun s => { s with lingers := true }).s.lingers ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with lingers := true }) :=
  ⟨moves_of_settled solo_copy, solo_moves (b := true) (extra := []) (by decide +kernel), by decide +kernel,
    fun h => absurd h.1 (by decide +kernel)⟩

/-- OutOfWorkflow: doc.go:49-50, the issue is out of the workflow. -/
theorem free_outOfWorkflow :
    MovesBody soloCase soloOut ∧ MovesBody soloCase (soloWith fun s => { s with outOfWorkflow := true }) ∧
      soloOut.s.outOfWorkflow ≠ (soloWith fun s => { s with outOfWorkflow := true }).s.outOfWorkflow ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with outOfWorkflow := true }) :=
  ⟨moves_of_settled solo_copy, solo_moves (b := true) (extra := []) (by decide +kernel), by decide +kernel,
    fun h => absurd h.1 (by decide +kernel)⟩

/-- OpenRuns: doc.go:188-196; runs leave it only in a Settle's second pass (doc.go:685-694). -/
theorem free_openRuns :
    MovesBody soloCase soloOut ∧ MovesBody soloCase (soloWith fun s => { s with openRuns := [default] }) ∧
      soloOut.s.openRuns ≠ (soloWith fun s => { s with openRuns := [default] }).s.openRuns ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with openRuns := [default] }) :=
  ⟨moves_of_settled solo_copy, solo_moves (b := true) (extra := []) (by decide +kernel), by decide +kernel,
    fun h => absurd h.1 (by decide +kernel)⟩

/-- TreeWaits: doc.go:197-199, the tree runs nothing yet for a cause other than its linger. -/
theorem free_treeWaits :
    MovesBody soloCase soloOut ∧ MovesBody soloCase (soloWith fun s => { s with treeWaits := true }) ∧
      soloOut.s.treeWaits ≠ (soloWith fun s => { s with treeWaits := true }).s.treeWaits ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with treeWaits := true }) :=
  ⟨moves_of_settled solo_copy, solo_moves (b := true) (extra := []) (by decide +kernel), by decide +kernel,
    fun h => absurd h.1 (by decide +kernel)⟩

/-- MergeCannotLand: doc.go:200-206, the issue's merge can no longer land in the tree. -/
theorem free_mergeCannotLand :
    MovesBody soloCase soloOut ∧ MovesBody soloCase (soloWith fun s => { s with mergeCannotLand := true }) ∧
      soloOut.s.mergeCannotLand ≠ (soloWith fun s => { s with mergeCannotLand := true }).s.mergeCannotLand ∧
      ¬ AttestationsSettled soloCase (soloWith fun s => { s with mergeCannotLand := true }) :=
  ⟨moves_of_settled solo_copy, solo_moves (b := true) (extra := []) (by decide +kernel), by decide +kernel,
    fun h => absurd h.1 (by decide +kernel)⟩

/-! ## `retroCase`: a move that enters a retro -/

/-- The implementer's retro, which stands after the line's last step. -/
def retroStep : LineStep := { (default : LineStep) with phase := Retro, role := Implementer }

/-- `soloCase` with a retro after `x`'s one step: the move enters the retro. -/
def retroCase : Stepping :=
  { soloCase with s.tasks := [{ dupTask with line := [dupStep, retroStep], wait := WaitAttestation }] }

/-- The task of `retroCase`. -/
abbrev retroTask : Task := retroCase.s.tasks.getD 0 default

/-- The copy's settle of `retroCase`: `x` enters its retro, a run of the implementer kept there and the task owed. -/
def retroOut : Stepping := settleAttestations retroCase

/-- The copy's settle of `retroCase` with Beneath `["c"]`: `x` held for its children at its retro, no run kept and
nothing owed. The whole `Entry` fixes the output's Beneath to that of the stepping the move starts from, and
`AttestFrame` leaves that stepping's Beneath free, so the output keeps `["c"]`. -/
def holdOut : Stepping := settleAttestations { retroCase with s.beneath := ["c"] }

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

/-- The stepping the held move starts from: `settleAt retroCase 0` with `x`'s wait left and Beneath `["c"]`, which
`AttestFrame` leaves free. -/
def retroB : Stepping :=
  { settleAt retroCase 0 with s.tasks := [{ retroTask with wait := "" }], s.beneath := ["c"] }

theorem retro_frame : AttestFrame (settleAt retroCase 0) retroB :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, [],
    (List.append_nil _).symm, by simp⟩

theorem retro_movesFrom :
    MovesFrom retroB 0 (carried0 retroCase) (ending0 retroCase).1 (ending0 retroCase).2 holdOut.s holdOut.effects := by
  unfold MovesFrom
  dsimp only
  refine ⟨fun h => absurd h (by decide +kernel), fun _ => ?_⟩
  unfold Entry
  dsimp only
  refine ⟨fun _ => ?_, fun h => absurd h (by decide +kernel), fun h => absurd h (by decide +kernel),
    fun h => absurd h (by decide +kernel), fun h => absurd h (by decide +kernel), fun h => absurd h (by decide +kernel),
    fun h => absurd h (by decide +kernel)⟩
  exact ⟨by decide +kernel, by decide +kernel⟩

theorem retro_settled : AttestationsSettled retroCase holdOut :=
  ⟨by decide +kernel,
    one_move (by decide +kernel) retro_frame rfl retro_movesFrom (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel)⟩

/-- Runs and Owed: doc.go:94-98 and 106-107. Entering the retro keeps a run of its role and claim at a new entry,
owes the task and Owed keeps it (doc.go:620-625); the move holds the start instead only where Beneath, Resting or
OpenChildren of the issue holds it (doc.go:642-652), and the input's three are empty. The held output starts from a
stepping whose Beneath `AttestFrame` leaves free (`retroB`). -/
theorem free_runs_owed :
    AttestationsSettled retroCase retroOut ∧ AttestationsSettled retroCase holdOut ∧
      retroOut.s.runs ≠ holdOut.s.runs ∧ retroOut.s.owed ≠ holdOut.s.owed :=
  ⟨copy_settled retroCase (by decide), retro_settled, by decide +kernel, by decide +kernel⟩

/-! ## The copy and doc.go disagree on the gate's read

doc.go:569-574: where the merge's gate is read, "before it is read, each task whose attestation is complete is made
done, and the ancestry read T's attestation waits for is asked (read_attestations), once in a step". The copy's
`mergeAttested` (Attest.lean:643-651) returns before `queueAttestationRead` once another task is not done, so a gate
that another task shuts asks no read. `gateRead` (GateRules.lean) states the read as the copy does. -/

/-- A run of `m`'s implementer at its place, so that `m`'s ancestry read can be asked. -/
def gateRun : Run := { (default : Run) with task := "m", place := 1, role := Implementer, entry := 1, given := true }

/-- `SettleAttest.gateCase` (`m` waits at its last step before its merge, `o` not done) with that run. -/
def gateReadCase : Stepping := { gateCase with s.runs := [gateRun] }

/-- On `gateReadCase` the gate is read and stays shut, and `m`, once passed, has a read due. The copy's own
`queueAttestationRead` after the rounds asks `m`'s read, but the copy's settle asks no read, and `m` still waits for
attestation. -/
theorem gate_read_not_asked :
    SettleAttest.MovesOn gateReadCase.s (gateReadCase.s.tasks.getD 0 default) ∧
    GateRead (gateReadCase.s.tasks.getD 0 default) ∧ ¬ GateOpensAt (settleAt gateReadCase 0) 0 ∧
    ReadDue gateReadCase.s { gateReadCase.s.tasks.getD 0 default with state := TaskPassed } ∧
    (queueAttestationRead (finishAttested gateReadCase) (finishAttested gateReadCase).s
      ((finishAttested gateReadCase).s.tasks.getD 0 default)).effects.any
        (fun f => f.kind == EffectReadInputs && f.inputs.task == "m") = true ∧
    (settleAttestations gateReadCase).effects.any (fun f => f.kind == EffectReadInputs) = false ∧
    ((settleAttestations gateReadCase).s.tasks.getD 0 default).wait = WaitAttestation := by
  decide +kernel

/-! ## The relations do not fix the settle -/

/-- `settle_moves_determines` is false: two outputs both in the relation `settle_moves` states, at one attesting input
whose tree does not linger, differ. -/
theorem settle_moves_not_determined :
    ¬ ∀ st A A' : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
      MovesBody st A → MovesBody st A' → A = A' := fun h =>
  free_issue.2.2 (congrArg (fun A : Stepping => A.s.issue)
    (h soloCase _ _ (by decide) (by decide) (by decide) (moves_of_settled free_issue.1)
      (moves_of_settled free_issue.2.1)))

/-- Nor does `AttestationsSettled`, the first pass of `settle_passes`. -/
theorem settled_not_determined :
    ¬ ∀ st A A' : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
      AttestationsSettled st A → AttestationsSettled st A' → A = A' := fun h =>
  free_issue.2.2 (congrArg (fun A : Stepping => A.s.issue)
    (h soloCase _ _ (by decide) (by decide) (by decide) free_issue.1 free_issue.2.1))

/-- `settle_moves_is_the_copy` is false: an output in the relation is not the copy's. -/
theorem settle_moves_not_the_copy :
    ¬ ∀ st A : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
      MovesBody st A → A = settleAttestations st := fun h =>
  free_issue.2.2 (congrArg (fun A : Stepping => A.s.issue)
    (h soloCase _ (by decide) (by decide) (by decide) (moves_of_settled free_issue.2.1))).symm

/-! ## Controls: the relation and the shape check can fail at `soloCase`

The pairs above are not the work of a relation or a check that holds of everything. At `soloCase` the relation rejects
the input left as it is (the rule asks the end of `x`'s step) and outputs that change the applied keys or `MovedAt`;
`SoloShape` rejects an output whose runs changed. -/

/-- The relation rejects `soloCase` left as it is, and outputs with other applied keys or another `MovedAt`. -/
theorem solo_rejects :
    ¬ MovesBody soloCase soloCase ∧ ¬ MovesBody soloCase (soloWith fun s => { s with applied := [default] }) ∧
      ¬ MovesBody soloCase (soloWith fun s => { s with movedAt := 1 }) := by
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
info: 'Workflow.SettleDetermined.idle_fixes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms idle_fixes
/--
info: 'Workflow.SettleDetermined.moves_fixes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms moves_fixes
/--
info: 'Workflow.SettleDetermined.settled_fixes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settled_fixes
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
info: 'Workflow.SettleDetermined.free_roundCap' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms free_roundCap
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
info: 'Workflow.SettleDetermined.settle_moves_not_determined' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settle_moves_not_determined
/--
info: 'Workflow.SettleDetermined.settled_not_determined' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settled_not_determined
/--
info: 'Workflow.SettleDetermined.settle_moves_not_the_copy' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settle_moves_not_the_copy
/--
info: 'Workflow.SettleDetermined.solo_rejects' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms solo_rejects
/--
info: 'Workflow.SettleDetermined.solo_shape_rejects' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms solo_shape_rejects
/--
info: 'Workflow.SettleDetermined.gate_read_not_asked' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms gate_read_not_asked

end Workflow.SettleDetermined
