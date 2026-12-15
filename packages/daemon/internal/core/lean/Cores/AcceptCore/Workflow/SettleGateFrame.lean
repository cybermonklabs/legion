import Cores.Acceptance.Settle.Common

/-!
# At a shut merge's gate the settle may rewrite every field the gate's frame does not name

doc.go:562-564: where `T`'s line merges and the place is its last step, "the merge's gate is read: where it is shut T
waits for attestation and the move stops there"; doc.go:652-661 says what the settle of the attestations changes
(tasks made done, rejoins, moves on) and nothing else. `settle_moves` and `settle_passes`' first pass
(`AttestationsSettled`) state the held move by `MovedStep`'s second clause (SettleAttest.lean:1503-1505):
`AttestFrame X Y` (Proofs.lean:3993-3996, which keeps only the runs, the owed tasks, the applied keys, `MovedAt`, every
task's place and the effects) and the task's wait and "not passed". `SettleKeeps.Kept` keeps seven more fields. Every
other field of the state is free there, and so is the rest of the held task and of every other task but its place.

`gateBase` is `gateCase` (m waits for attestation at its last step before its merge, its row completed; `o` is not
done, so the gate is shut) with a core-owned held start of `o` (episode 3) and the allocator at 3. The copy's settle of
the attestations changes nothing there (`base_facts`). Each planted output below changes one field the frame does not
name, and meets `AttestationsSettled` (`*_settled`); so the planted pass (`patched`) meets `settle_moves`' statement and
the planted `Settle` meets `settle_passes`' statement for every input (`*_moves`, `*_passes`, through the head's
`Acceptance.Settle.Common`, whose `settleMovesFor_copy` and `settlePassesFor_copy` check that `SettleMovesFor` and
`SettlePassesFor` are the registered statements word for word):

- `heldOut`: `m` is put in the state held (doc.go:69, "held for another cause"), still waiting for attestation, with no
  notice: no step works where it stands, and the gate never moves it.
- `doneOut`: `m` is made done at its last step, its merge never run and its gate shut. `AttestRule`'s fourth clause
  asks only "waits for attestation and not passed", and its last clause (`DoneOrigin`) counts "it moved on by its own
  move" (SettleAttest.lean:1767) even where the gate held that move.
- `waiterOut`: the held start of `o` leaves `AgentWaiters` with no moot (doc.go:109-110: a core-owned wait ends only
  at its Close or Moot), so its start obligation is orphaned.
- `rowOut`: `m`'s completed row is erased, so its work no longer stands (doc.go:653) once the gate opens.
- `allocOut`: the allocator goes back to 2, so the next effect takes id 3, the episode of the open start.
- `ownerOut`: the issue's owner changes, so every later notice goes to another claim.
- `attestsOut`: the plan stops attesting.
- `tellOut`: a tell no rule sends: `o`'s worker is told that input `m` failed its attestation at a head `m` never had
  (`AttestFrame` lets the pass add any tell or ancestry read).
-/

namespace AccCoreWf.SettleGateFrame

open Workflow SettleFrame SettleAttest SettlePasses Acceptance.Settle

/-- A core-owned held start of task `o` at its place 1, episode 3. -/
def w0 : AgentWaiter :=
  { generation := 0, task := "o", place := 1, role := Implementer, claim := "c", agent := "a", claimAgent := "a",
    since := 1, episode := 3, childrenHeld := false, start := default }

/-- `gateCase` with an issue key and owner, `o` waiting for its agent with its held start `w0`, the allocator at 3. -/
def gateBase : Stepping :=
  { gateCase with
    s.issue := "L-7", s.owner := "L-1/architect", s.agentWaiters := [w0], s.lastEffect := 3,
    s.tasks := [gateCase.s.tasks.getD 0 default, { gateCase.s.tasks.getD 1 default with wait := WaitAgent }] }

/-- Controls: the copy's settle of the attestations is the identity at `gateBase`: `m` moves on by the rule, the gate
is read and shut, and `m` still waits for attestation. -/
theorem base_facts :
    (settleAttestations gateBase).s = gateBase.s ∧ (settleAttestations gateBase).effects = [] ∧
    SettleAttest.MovesOn gateBase.s (gateBase.s.tasks.getD 0 default) ∧ GateRead (gateBase.s.tasks.getD 0 default) ∧
    ¬ GateOpensAt (settleAt gateBase 0) 0 := by
  decide +kernel

/-- Any output that keeps what `Kept` and the gate's frame name, adds only tells and ancestry reads, leaves `m`
waiting for attestation and not passed, and leaves `o` as it was, meets `AttestationsSettled` at `gateBase`. -/
theorem gate_settled (A : Stepping) (hK : SettleKeeps.Kept gateBase A)
    (happ : A.s.applied = gateBase.s.applied) (hmv : A.s.movedAt = gateBase.s.movedAt)
    (hruns : A.s.runs = gateBase.s.runs) (howed : A.s.owed = gateBase.s.owed)
    (hid : A.s.tasks.map (·.id) = gateBase.s.tasks.map (·.id))
    (hatm : A.s.tasks.map (·.«at») = gateBase.s.tasks.map (·.«at»))
    (heff : ∀ f ∈ A.effects, f.kind = EffectTell ∨ f.kind = EffectReadInputs)
    (hw : (A.s.tasks.getD 0 default).wait = WaitAttestation)
    (hs : (A.s.tasks.getD 0 default).state ≠ TaskPassed)
    (h1 : A.s.tasks.getD 1 default = gateBase.s.tasks.getD 1 default) :
    AttestationsSettled gateBase A := by
  have hfin : (finishAttested gateBase).s = gateBase.s := by decide +kernel
  have hfe : (finishAttested gateBase).effects = [] := by decide +kernel
  have hflen : (finishedTasks gateBase.s).length = 2 := by decide +kernel
  have hlen : gateBase.s.tasks.length = 2 := by decide
  refine settled_of gateBase A A.effects hK rfl rfl happ hmv hid (List.nil_append _).symm ?_ ?_ ?_
  · intro j hj
    rw [hlen] at hj
    match j, hj with
    | 0, _ => exact Or.inr (Or.inr ⟨Or.inl (by decide +kernel), Or.inl hw⟩)
    | 1, _ => exact Or.inl h1
    | n + 2, h => exact absurd h (by omega)
  · intro j hj
    rw [hlen] at hj
    match j, hj with
    | 0, _ =>
      unfold AttestRule
      dsimp only
      exact ⟨fun hp _ => absurd hp (by decide +kernel), fun h _ => absurd h (by decide +kernel),
        fun _ h => absurd h (by decide +kernel), fun _ _ _ => ⟨hw, hs⟩, fun h => absurd h (by decide +kernel),
        fun hp _ => absurd hp (by decide +kernel), fun _ _ => Or.inr (Or.inl base_facts.2.2.1)⟩
    | 1, _ =>
      unfold AttestRule
      dsimp only
      rw [h1]
      exact ⟨fun hp _ => absurd hp (by decide +kernel), fun h _ => absurd h (by decide +kernel),
        fun h _ => absurd h (by decide +kernel), fun h _ _ => absurd h (by decide +kernel),
        fun h => absurd h (by decide +kernel), fun hp _ => absurd hp (by decide +kernel),
        fun h _ => absurd h (by decide +kernel)⟩
    | n + 2, h => exact absurd h (by omega)
  · have hAF : AttestFrame (finishAttested gateBase) A :=
      ⟨by rw [hfin]; exact hruns, by rw [hfin]; exact howed, by rw [hfin]; exact happ, by rw [hfin]; exact hmv,
        by rw [hfin]; exact hatm, A.effects, by rw [hfe]; rfl, heff⟩
    refine ⟨fun k => if k = 0 then finishAttested gateBase else A, ?_, ?_, ?_, ?_, ?_⟩
    · show Keeps3 gateBase.s (if (0 : Nat) = 0 then finishAttested gateBase else A).s
      rw [if_pos rfl, hfin]
      exact Keeps3.refl _
    · show AttestFrame gateBase (if (0 : Nat) = 0 then finishAttested gateBase else A)
      rw [if_pos rfl]
      exact finishAttested_frame gateBase
    · show (if (0 : Nat) = 0 then finishAttested gateBase else A).s.tasks = finishedTasks gateBase.s
      rw [if_pos rfl]
      exact finishAttested_tasks gateBase
    · show (if (finishedTasks gateBase.s).length = 0 then finishAttested gateBase else A) = A
      rw [hflen]
      rfl
    · intro k hk
      rw [hflen] at hk
      match k, hk with
      | 0, _ =>
        show SettleStep gateBase 0 (if (0 : Nat) = 0 then finishAttested gateBase else A)
          (if (0 + 1 : Nat) = 0 then finishAttested gateBase else A)
        rw [if_pos rfl, if_neg (by decide)]
        unfold SettleStep
        dsimp only
        refine ⟨fun h => absurd h (by decide +kernel), fun _ => ?_, fun _ hn => (hn (by decide +kernel)).elim⟩
        unfold MovedStep
        dsimp only
        exact ⟨fun h => absurd h (by decide +kernel), fun _ _ => ⟨hAF, hw, hs⟩⟩
      | 1, _ =>
        show SettleStep gateBase 1 (if (1 : Nat) = 0 then finishAttested gateBase else A)
          (if (1 + 1 : Nat) = 0 then finishAttested gateBase else A)
        rw [if_neg (by decide), if_neg (by decide)]
        unfold SettleStep
        dsimp only
        exact ⟨fun h => absurd h (by decide +kernel), fun h => absurd h (by decide +kernel), fun _ _ => rfl⟩
      | n + 2, h => exact absurd h (by omega)

/-! ## The planted outputs -/

/-- `m` held, still waiting for attestation. -/
def heldOut : Stepping :=
  { gateBase with
    s.tasks := [{ gateBase.s.tasks.getD 0 default with state := TaskHeld }, gateBase.s.tasks.getD 1 default] }

/-- `m` made done at its last step, still waiting for attestation: its merge never runs. -/
def doneOut : Stepping :=
  { gateBase with
    s.tasks := [{ gateBase.s.tasks.getD 0 default with state := TaskDone }, gateBase.s.tasks.getD 1 default] }

/-- The held start of `o` dropped, with no moot. -/
def waiterOut : Stepping := { gateBase with s.agentWaiters := [] }

/-- `m`'s completed row erased. -/
def rowOut : Stepping := { gateBase with s.rows := [] }

/-- The allocator moved back to 2. -/
def allocOut : Stepping := { gateBase with s.lastEffect := 2 }

/-- Another owner. -/
def ownerOut : Stepping := { gateBase with s.owner := "L-9/architect" }

/-- The plan no longer attests. -/
def attestsOut : Stepping := { gateBase with s.attests := false }

/-- A tell to `o`'s worker that input `m` failed its attestation at a head `m` never had. -/
def junkTell : Effect :=
  { (default : Effect) with
    id := 4, kind := EffectTell,
    tell := { claim := "c", role := Implementer, task := "o", why := "input m failed its attestation at head bad" } }

/-- The spurious tell emitted. -/
def tellOut : Stepping := { gateBase with s.lastEffect := 4, effects := [junkTell] }

theorem heldOut_settled : AttestationsSettled gateBase heldOut :=
  gate_settled heldOut ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl rfl rfl rfl (by decide +kernel) (by decide +kernel)
    (by decide) (by decide +kernel) (by decide +kernel) (by decide +kernel)

theorem doneOut_settled : AttestationsSettled gateBase doneOut :=
  gate_settled doneOut ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl rfl rfl rfl (by decide +kernel) (by decide +kernel)
    (by decide) (by decide +kernel) (by decide +kernel) (by decide +kernel)

theorem waiterOut_settled : AttestationsSettled gateBase waiterOut :=
  gate_settled waiterOut ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl rfl rfl rfl rfl rfl (by decide)
    (by decide +kernel) (by decide +kernel) rfl

theorem rowOut_settled : AttestationsSettled gateBase rowOut :=
  gate_settled rowOut ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl rfl rfl rfl rfl rfl (by decide)
    (by decide +kernel) (by decide +kernel) rfl

theorem allocOut_settled : AttestationsSettled gateBase allocOut :=
  gate_settled allocOut ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl rfl rfl rfl rfl rfl (by decide)
    (by decide +kernel) (by decide +kernel) rfl

theorem ownerOut_settled : AttestationsSettled gateBase ownerOut :=
  gate_settled ownerOut ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl rfl rfl rfl rfl rfl (by decide)
    (by decide +kernel) (by decide +kernel) rfl

theorem attestsOut_settled : AttestationsSettled gateBase attestsOut :=
  gate_settled attestsOut ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl rfl rfl rfl rfl rfl (by decide)
    (by decide +kernel) (by decide +kernel) rfl

theorem tellOut_settled : AttestationsSettled gateBase tellOut :=
  gate_settled tellOut ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl rfl rfl rfl rfl rfl (by decide)
    (by decide +kernel) (by decide +kernel) rfl

/-- Each planted pass meets `settle_moves`' statement for every input. -/
theorem planted_moves :
    SettleMovesFor (patched gateBase heldOut) ∧ SettleMovesFor (patched gateBase doneOut) ∧
    SettleMovesFor (patched gateBase waiterOut) ∧
    SettleMovesFor (patched gateBase rowOut) ∧ SettleMovesFor (patched gateBase allocOut) ∧
    SettleMovesFor (patched gateBase ownerOut) ∧ SettleMovesFor (patched gateBase attestsOut) ∧
    SettleMovesFor (patched gateBase tellOut) :=
  ⟨patched_moves heldOut_settled, patched_moves doneOut_settled, patched_moves waiterOut_settled,
    patched_moves rowOut_settled, patched_moves allocOut_settled, patched_moves ownerOut_settled,
    patched_moves attestsOut_settled, patched_moves tellOut_settled⟩

/-- Each planted `Settle` meets `settle_passes`' statement for every input. -/
theorem planted_passes :
    SettlePassesFor (settleWith (patched gateBase heldOut)) ∧ SettlePassesFor (settleWith (patched gateBase doneOut)) ∧
    SettlePassesFor (settleWith (patched gateBase waiterOut)) ∧
    SettlePassesFor (settleWith (patched gateBase rowOut)) ∧ SettlePassesFor (settleWith (patched gateBase allocOut)) ∧
    SettlePassesFor (settleWith (patched gateBase ownerOut)) ∧
    SettlePassesFor (settleWith (patched gateBase attestsOut)) ∧
    SettlePassesFor (settleWith (patched gateBase tellOut)) :=
  ⟨patched_passes heldOut_settled, patched_passes doneOut_settled, patched_passes waiterOut_settled,
    patched_passes rowOut_settled, patched_passes allocOut_settled, patched_passes ownerOut_settled,
    patched_passes attestsOut_settled, patched_passes tellOut_settled⟩

/-- Controls: at `gateBase` the copy's `Settle` leaves `m` running and waiting for attestation, keeps `o`'s held start,
`m`'s completed row, the allocator, the owner and the plan's attestation, and emits nothing. -/
theorem copy_facts :
    ((settle gateBase.s gateBase.«at»).1.tasks.getD 0 default).state = TaskRunning ∧
    ((settle gateBase.s gateBase.«at»).1.tasks.getD 0 default).wait = WaitAttestation ∧
    (settle gateBase.s gateBase.«at»).1.agentWaiters = [w0] ∧ (settle gateBase.s gateBase.«at»).1.rows ≠ [] ∧
    (settle gateBase.s gateBase.«at»).1.lastEffect = 3 ∧ (settle gateBase.s gateBase.«at»).1.owner = "L-1/architect" ∧
    (settle gateBase.s gateBase.«at»).1.attests = true ∧ (settle gateBase.s gateBase.«at»).2 = [] := by
  decide +kernel

/-- Each planted `Settle` differs from the copy's in its one field: the dropped start is neither closed nor mooted,
the next effect after the planted allocator takes id 3, the dropped start's episode, and the spurious tell is sent. -/
theorem planted_differ :
    ((settleWith (patched gateBase heldOut) gateBase.s gateBase.«at»).1.tasks.getD 0 default).state = TaskHeld ∧
    ((settleWith (patched gateBase doneOut) gateBase.s gateBase.«at»).1.tasks.getD 0 default).state = TaskDone ∧
    ((settleWith (patched gateBase doneOut) gateBase.s gateBase.«at»).1.tasks.getD 0 default).«at» = 1 ∧
    (settleWith (patched gateBase waiterOut) gateBase.s gateBase.«at»).1.agentWaiters = [] ∧
    (settleWith (patched gateBase waiterOut) gateBase.s gateBase.«at»).2 = [] ∧
    (settleWith (patched gateBase rowOut) gateBase.s gateBase.«at»).1.rows = [] ∧
    (settleWith (patched gateBase allocOut) gateBase.s gateBase.«at»).1.lastEffect + 1 = w0.episode ∧
    (settleWith (patched gateBase ownerOut) gateBase.s gateBase.«at»).1.owner = "L-9/architect" ∧
    (settleWith (patched gateBase attestsOut) gateBase.s gateBase.«at»).1.attests = false ∧
    (settleWith (patched gateBase tellOut) gateBase.s gateBase.«at»).2 = [junkTell] := by
  rw [settleWith_patched_at gateBase heldOut rfl, settleWith_patched_at gateBase doneOut rfl,
    settleWith_patched_at gateBase waiterOut rfl,
    settleWith_patched_at gateBase rowOut rfl, settleWith_patched_at gateBase allocOut rfl,
    settleWith_patched_at gateBase ownerOut rfl, settleWith_patched_at gateBase attestsOut rfl,
    settleWith_patched_at gateBase tellOut rfl]
  decide +kernel

/-- `m` left waiting for nothing while the gate is shut. -/
def movedOut : Stepping :=
  { gateBase with
    s.tasks := [{ gateBase.s.tasks.getD 0 default with wait := "" }, gateBase.s.tasks.getD 1 default] }

/-- Negative control: at the same input the statement does reject a held move that leaves `m`'s wait, by
`AttestRule`'s fourth clause; the slack above is in what the frame does not name. -/
theorem movedOut_rejected : ¬ AttestationsSettled gateBase movedOut := by
  rintro ⟨-, -, -, -, -, m, -, -, hr⟩
  have h := (((hr rfl rfl).1 0 (by decide)).2.2.2.1 base_facts.2.2.1 base_facts.2.2.2.1 base_facts.2.2.2.2).1
  exact absurd h (by decide +kernel)

/-- info: 'AccCoreWf.SettleGateFrame.base_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms base_facts
/-- info: 'AccCoreWf.SettleGateFrame.gate_settled' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_settled
/-- info: 'AccCoreWf.SettleGateFrame.planted_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms planted_moves
/-- info: 'AccCoreWf.SettleGateFrame.planted_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms planted_passes
/-- info: 'AccCoreWf.SettleGateFrame.copy_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_facts
/-- info: 'AccCoreWf.SettleGateFrame.planted_differ' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms planted_differ
/-- info: 'AccCoreWf.SettleGateFrame.movedOut_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms movedOut_rejected

end AccCoreWf.SettleGateFrame
