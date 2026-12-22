import Cores.Acceptance.Settle.Common

/-!
# At a shut merge's gate the settle keeps every field the held move does not write

doc.go "To record a pass": where `T`'s line merges and the place is its last step, "the merge's gate is read: where it
is shut T waits for attestation and the move stops there"; doc.go "To move on", "a pass the merge's gate holds moves and
tells nothing"; doc.go "The merge's gate opens", before the gate is read each task whose attestation is complete is made
done and the ancestry read is asked. `MovedStep`'s held clause states that move whole (`HeldMove`: the gate read, then
`T` waits for attestation), and `SettleChain` starts with the rounds whole (`RoundsWrite`); both write within the
rounds' frame (`RoundsFrame`: only the tasks, the told messages of an input's head, the last effect id and the running
agents' cache change, the effects are numbered from the last one, and each is an ancestry read or an input head's passed
message told once). The chain is the copy's settle (`SettleAttest.chain_is_the_copy`).

`gateBase` is `gateCase` (m waits for attestation at its last step before its merge, its row completed; `o` is not
done, so the gate is shut) with a read of `m`'s own head `h` standing, a core-owned held start of `o` (episode 3) and
the allocator at 3. The copy's settle of the attestations changes nothing there (`base_facts`). The read of `h` stands
because a task that waits at the merge's gate whose read is due and can never be asked, no run of it standing, is
returned by the settle's return pass (LEGION's decision of 2026-12-17 08:05Z), and this module reads a shut gate the
later passes keep. Each planted output below changes one field the held move does not write, and the statements
reject it (`*_moves_rejected` through `settle_moves`' statement, `*_passes_rejected`
through `settle_passes`', by `Acceptance.Settle.Common`'s `SettleMovesFor` and `SettlePassesFor`, which
`settleMovesFor_copy` and `settlePassesFor_copy` check are the registered statements word for word):

- `heldOut`: `m` is put in the state held (doc.go "State", Tasks: "held for another cause"), still waiting for
  attestation.
- `doneOut`: `m` is made done at its last step, its merge never run and its gate shut.
- `waiterOut`: the held start of `o` leaves `AgentWaiters` with no moot (doc.go "State", AgentWaiters).
- `rowOut`: `m`'s completed row is erased, so its work no longer stands (doc.go "To settle the attestations") once the
  gate opens.
- `allocOut`: the allocator goes back to 2, so the next effect takes id 3, the episode of the open start.
- `ownerOut`: the issue's owner changes, so every later notice goes to another claim.
- `attestsOut`: the plan stops attesting.
- `tellOut`: a tell no rule sends: `o`'s worker is told that input `m` failed its attestation at a head `m` never had.
-/

namespace Workflow.Acceptance.Settle.SettleGateFrame

open Workflow SettleFrame SettleAttest SettlePasses SettleRules SettleKeeps Acceptance.Settle

/-- A core-owned held start of task `o` at its place 1, episode 3. -/
def w0 : AgentWaiter :=
  { generation := 0, task := "o", place := 1, role := Implementer, claim := "c", agent := "a", claimAgent := "a",
    since := 1, episode := 3, childrenHeld := false, start := default }

/-- `gateCase` with an issue key and owner, a read of `m`'s own head `h` standing, `o` waiting for its agent with its
held start `w0`, the allocator at 3. -/
def gateBase : Stepping :=
  { gateCase with
    s.issue := "L-7", s.owner := "L-1/architect", s.agentWaiters := [w0], s.lastEffect := 3,
    s.tasks := [{ gateCase.s.tasks.getD 0 default with
        joinedHead := "h", joinedInputs := [{ key := "head:m", head := "h" }], readComparedKnown := true },
      { gateCase.s.tasks.getD 1 default with wait := WaitAgent }] }

/-- Controls: the copy's pass of the settle of the attestations is the identity at `gateBase`, so its settle is: `m`
moves on by the rule, the gate is read and shut, and `m` still waits for attestation. -/
theorem base_facts :
    (settlePass gateBase).s = gateBase.s ∧ (settlePass gateBase).effects = [] ∧
    SettleAttest.MovesOn gateBase.s (gateBase.s.tasks.getD 0 default) ∧ GateRead (gateBase.s.tasks.getD 0 default) ∧
    ¬ GateOpensAt (settleAt gateBase 0) 0 := by
  decide +kernel

/-- The copy's pass leaves `gateBase`. -/
theorem base_still : settlePass gateBase = gateBase := by
  have h1 := base_facts.1
  have h2 := base_facts.2.1
  have h3 : (settlePass gateBase).«at» = gateBase.«at» := (SettleKeeps.Kept.settlePass (SettleKeeps.Kept.refl _)).1
  generalize settlePass gateBase = y at h1 h2 h3
  obtain ⟨s, e, a⟩ := y
  simp only at h1 h2 h3
  subst h1 h2 h3
  rfl

/-! ## Any chain from `gateBase` -/

/-- Along any chain of the settle's steps from `gateBase`, the rounds and the held move of `m` write only what
`RoundsFrame` names, and every task stays as it was: nothing is complete, and `m` already waits for attestation. The
chain is the copy's settle, which is the identity there (`base_facts`). -/
theorem gate_chain {A : Stepping} (h : SettleChain gateBase A) :
    RoundsFrame gateBase A ∧ A.s.tasks = gateBase.s.tasks := by
  rw [chain_is_the_copy (by decide +kernel) rfl rfl h]
  have hs := base_facts.1
  refine ⟨⟨by unfold Keeps4; decide +kernel, by decide +kernel, fun T hT => by rw [hs]; exact hT, [],
    by decide +kernel, by decide +kernel, by simp⟩, congrArg State.tasks hs⟩

theorem keeps4_fields {a b : State} (h : Keeps4 a b) :
    b.agentWaiters = a.agentWaiters ∧ b.rows = a.rows ∧ b.owner = a.owner ∧ b.attests = a.attests ∧
      b.openRuns = a.openRuns ∧ b.lingers = a.lingers ∧ b.owed = a.owed := by
  rw [h]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- A first pass at `gateBase` that meets `settle_moves`' statement leaves its chain's output. -/
theorem settled_chain {A : Stepping} (h : MovesBody gateBase A) : RoundsFrame gateBase A ∧ A.s.tasks = gateBase.s.tasks := by
  obtain ⟨-, -, -, -, m, -, -, hr⟩ := h
  exact gate_chain (hr (by decide +kernel) (by decide +kernel)).2

/-- The run end, held release and carried join of a `Settle` at `gateBase` keep what its first pass left: no run is
open, no task is held at its retro and no join is carried, so these passes change only the tasks' join marks. -/
theorem gate_later {A B C D : Stepping} (hA : AttestationsRepeated gateBase A) (hB : RunsEnded none A B)
    (hC : HeldReleased B C) (hD : JoinedAgain C D) :
    RoundsFrame gateBase A ∧ A.s.tasks = gateBase.s.tasks ∧
      D.s.agentWaiters = A.s.agentWaiters ∧ D.s.rows = A.s.rows ∧ D.s.owner = A.s.owner ∧
      D.s.attests = A.s.attests ∧ D.s.told = A.s.told ∧ D.s.tasks = A.s.tasks.map SettleKeeps.joinedTask ∧
      D.s.lastEffect = A.s.lastEffect ∧ D.effects = A.effects := by
  have hAb : A = gateBase := hA.still fun y hy => by
    have hc : SettleChain gateBase y := by
      obtain ⟨-, -, -, -, -, m, -, -, hr⟩ := hy
      exact (hr (by decide +kernel) (by decide +kernel)).2
    rw [chain_is_the_copy (by decide +kernel) rfl rfl hc, base_still]
  have hL : AttestationsSettled gateBase A := by
    have h := hA.last
    rw [hAb] at h ⊢
    exact h
  obtain ⟨hRW, hT⟩ := settled_chain (moves_of_settled hL)
  obtain ⟨-, -, -, -, hno, hlin, -⟩ := keeps4_fields hRW.1
  have hno' : A.s.openRuns = [] := by rw [hno]; decide +kernel
  have hlin' : A.s.lingers = false := by rw [hlin]; decide +kernel
  have hcj : SettleKeeps.carriedJoins A.s.tasks = [] := by rw [hT]; decide +kernel
  have hn : ∀ k, k < A.s.tasks.length → ¬ HeldAtRetro (A.s.tasks.getD k default) := by rw [hT]; decide +kernel
  have hrun : SettleRules.runEnds A.s A.effects none = ([], A.s.owed, A.s.lastEffect) := by
    unfold SettleRules.runEnds
    rw [hno']
    rfl
  subst hB
  have hCB := later_same hC (fun k hk => hn k hk)
  subst hCB
  rw [hD.2 hlin']
  simp only [hrun, hcj]
  refine ⟨hRW, hT, ?_⟩
  simp [SettleKeeps.numbered, SettleKeeps.lastOf]

/-- `gateBase`'s owner, rows, held start, attestation and allocator, which no held move writes. -/
theorem gate_kept {A : Stepping} (h : RoundsFrame gateBase A) :
    A.s.agentWaiters = [w0] ∧ A.s.rows = gateBase.s.rows ∧ A.s.owner = "L-1/architect" ∧ A.s.attests = true ∧
      A.s.lastEffect = 3 + Int64.ofNat A.effects.length ∧
      (∀ f ∈ A.effects, f.kind = EffectTell → ∃ T ∈ A.s.told, T ∉ gateBase.s.told) := by
  obtain ⟨hk, -, -, l, hl, hn, hf⟩ := h
  obtain ⟨h1, h2, h3, h4, -⟩ := keeps4_fields hk
  have hl' : A.effects = l := by rw [hl]; rfl
  refine ⟨h1, h2, h3, by rw [h4]; rfl, by rw [hn, hl']; rfl, fun f hf' hk' => ?_⟩
  rw [hl'] at hf'
  rcases hf f hf' with h | ⟨-, -, T, hT, -, hT2⟩
  · rw [h] at hk'
    exact absurd hk' (by decide)
  · exact ⟨T, hT, hT2⟩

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

/-- A chain's output at `gateBase` is none of the planted outputs. -/
theorem chain_rejects {A : Stepping} (hRW : RoundsFrame gateBase A) (hT : A.s.tasks = gateBase.s.tasks) :
    A ≠ heldOut ∧ A ≠ doneOut ∧ A ≠ waiterOut ∧ A ≠ rowOut ∧ A ≠ allocOut ∧ A ≠ ownerOut ∧ A ≠ attestsOut ∧
      A ≠ tellOut := by
  obtain ⟨hw, hr, ho, ha, hn, hf⟩ := gate_kept hRW
  refine ⟨fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_⟩
  all_goals subst h
  · exact absurd hT (by decide +kernel)
  · exact absurd hT (by decide +kernel)
  · exact absurd hw (by decide +kernel)
  · exact absurd hr (by decide +kernel)
  · exact absurd hn (by decide +kernel)
  · exact absurd ho (by decide +kernel)
  · exact absurd ha (by decide +kernel)
  · obtain ⟨T, hT1, hT2⟩ := hf junkTell (by decide) rfl
    exact hT2 hT1

/-! ## The statements reject the planted outputs -/

/-- `settle_moves`' statement rejects each planted pass, at `gateBase`. -/
theorem planted_moves_rejected :
    ¬ SettleMovesFor (patched gateBase heldOut) ∧ ¬ SettleMovesFor (patched gateBase doneOut) ∧
    ¬ SettleMovesFor (patched gateBase waiterOut) ∧
    ¬ SettleMovesFor (patched gateBase rowOut) ∧ ¬ SettleMovesFor (patched gateBase allocOut) ∧
    ¬ SettleMovesFor (patched gateBase ownerOut) ∧ ¬ SettleMovesFor (patched gateBase attestsOut) ∧
    ¬ SettleMovesFor (patched gateBase tellOut) := by
  have key : ∀ out : Stepping, SettleMovesFor (patched gateBase out) → RoundsFrame gateBase out ∧
      out.s.tasks = gateBase.s.tasks := fun out h => by
    have hb := h gateBase (by decide +kernel)
    rw [patched_bad] at hb
    exact settled_chain hb
  refine ⟨fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_⟩
  · obtain ⟨h1, h2⟩ := key _ h; exact (chain_rejects h1 h2).1 rfl
  · obtain ⟨h1, h2⟩ := key _ h; exact (chain_rejects h1 h2).2.1 rfl
  · obtain ⟨h1, h2⟩ := key _ h; exact (chain_rejects h1 h2).2.2.1 rfl
  · obtain ⟨h1, h2⟩ := key _ h; exact (chain_rejects h1 h2).2.2.2.1 rfl
  · obtain ⟨h1, h2⟩ := key _ h; exact (chain_rejects h1 h2).2.2.2.2.1 rfl
  · obtain ⟨h1, h2⟩ := key _ h; exact (chain_rejects h1 h2).2.2.2.2.2.1 rfl
  · obtain ⟨h1, h2⟩ := key _ h; exact (chain_rejects h1 h2).2.2.2.2.2.2.1 rfl
  · obtain ⟨h1, h2⟩ := key _ h; exact (chain_rejects h1 h2).2.2.2.2.2.2.2 rfl

/-- The later passes of the copy's `Settle`, run on a planted first pass's output at `gateBase`. -/
def later (out : Stepping) : Stepping :=
  endOverRuns (releaseBlockingAttesters
    (returnLacking (joinCarried (releaseHeldRetro (endOverRuns out none))))) none

/-- `settle_passes`' statement rejects each planted `Settle`, at `gateBase`: its later passes keep what the first pass
left. No run stands, so the blocking-attester release and the final run end leave it unchanged too. -/
theorem planted_passes_rejected :
    ¬ SettlePassesFor (settleWith (patchedSettle gateBase heldOut)) ∧
    ¬ SettlePassesFor (settleWith (patchedSettle gateBase doneOut)) ∧
    ¬ SettlePassesFor (settleWith (patchedSettle gateBase waiterOut)) ∧
    ¬ SettlePassesFor (settleWith (patchedSettle gateBase rowOut)) ∧
    ¬ SettlePassesFor (settleWith (patchedSettle gateBase allocOut)) ∧
    ¬ SettlePassesFor (settleWith (patchedSettle gateBase ownerOut)) ∧
    ¬ SettlePassesFor (settleWith (patchedSettle gateBase attestsOut)) ∧
    ¬ SettlePassesFor (settleWith (patchedSettle gateBase tellOut)) := by
  have key : ∀ out : Stepping, SettlePassesFor (settleWith (patchedSettle gateBase out)) →
      ∃ A, RoundsFrame gateBase A ∧ A.s.tasks = gateBase.s.tasks ∧
        (later out).s.agentWaiters = A.s.agentWaiters ∧ (later out).s.rows = A.s.rows ∧
        (later out).s.owner = A.s.owner ∧ (later out).s.attests = A.s.attests ∧ (later out).s.told = A.s.told ∧
        (later out).s.tasks = A.s.tasks.map SettleKeeps.joinedTask ∧ (later out).s.lastEffect = A.s.lastEffect ∧
        (later out).effects = A.effects := fun out h => by
<<<<<<< HEAD
    obtain ⟨A, B, C, D, E, F, hA, hB, hC, hD, hE, hF, hS⟩ :=
      h gateBase.s gateBase.«at» (by decide +kernel)
    rw [settleWith_patchedSettle_at gateBase out rfl] at hS
||||||| 78952305fa53
    obtain ⟨A, B, C, D, hA, hB, hC, hD, hS⟩ := h gateBase.s gateBase.«at» (by decide +kernel)
    rw [settleWith_patchedSettle_at gateBase out rfl] at hS
=======
    obtain ⟨R, A, B, C, D, hR0, hA, hB, hC, hD, hS⟩ := h gateBase.s gateBase.«at» (by decide +kernel)
    rw [show R = releaseVerifying { s := gateBase.s, effects := [], «at» := gateBase.«at» } from hR0,
      releaseVerifying_of_none _ (by decide +kernel)] at hA
    rw [settleWith_patchedSettle_at gateBase out rfl (releaseVerifying_of_none _ (by decide +kernel))] at hS
>>>>>>> origin/main
    obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10⟩ := gate_later hA hB hC hD
    have hD0 : returnLacking D = D := returnLacking_read (by rw [h8, h2]; decide +kernel)
    have hAr : A.s.openRuns = [] := by rw [hA.kept.2.1]; decide +kernel
    have hBr : B.s.openRuns = [] := by
      rw [hB]
      simp [hAr]
    have hCr : C.s.openRuns = [] := hC.1.2.1.trans hBr
    have hCl : C.s.lingers = false := lingers_released hA.kept (by decide +kernel) hB hC
    have hDr : D.s.openRuns = [] := by rw [hD.2 hCl]; exact hCr
    have hE0 : E = D := by
      rw [hD0] at hE
      exact hE.eq_of_noOpenRuns hDr
    have hF0 : F = D := by
      have hRn : SettleRules.runEnds D.s D.effects none = ([], D.s.owed, D.s.lastEffect) := by
        unfold SettleRules.runEnds
        rw [hDr]
        rfl
      have hfilter : D.s.openRuns.filter (fun r => !decide (RunOver D.s none r)) = D.s.openRuns := by
        rw [hDr]
        rfl
      rw [hE0] at hF
      rw [hF]
      simp only [hfilter, hRn, List.append_nil]
    rw [hF0] at hS
    have hs : (later out).s = D.s := congrArg Prod.fst hS
    have he : (later out).effects = D.effects := congrArg Prod.snd hS
    exact ⟨A, h1, h2, by rw [hs, h3], by rw [hs, h4], by rw [hs, h5], by rw [hs, h6], by rw [hs, h7], by rw [hs, h8],
      by rw [hs, h9], by rw [he, h10]⟩
  refine ⟨fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_, fun h => ?_⟩
  · obtain ⟨A, -, hT, -, -, -, -, -, h8, -⟩ := key _ h
    rw [hT] at h8
    exact absurd h8 (by decide +kernel)
  · obtain ⟨A, -, hT, -, -, -, -, -, h8, -⟩ := key _ h
    rw [hT] at h8
    exact absurd h8 (by decide +kernel)
  · obtain ⟨A, hR, -, h3, -⟩ := key _ h
    rw [(gate_kept hR).1] at h3
    exact absurd h3 (by decide +kernel)
  · obtain ⟨A, hR, -, -, h4, -⟩ := key _ h
    rw [(gate_kept hR).2.1] at h4
    exact absurd h4 (by decide +kernel)
  · obtain ⟨A, hR, -, -, -, -, -, -, -, h9, h10⟩ := key _ h
    have he : A.effects = [] := by rw [← h10]; decide +kernel
    rw [(gate_kept hR).2.2.2.2.1, he] at h9
    exact absurd h9 (by decide +kernel)
  · obtain ⟨A, hR, -, -, -, h5, -⟩ := key _ h
    rw [(gate_kept hR).2.2.1] at h5
    exact absurd h5 (by decide +kernel)
  · obtain ⟨A, hR, -, -, -, -, h6, -⟩ := key _ h
    rw [(gate_kept hR).2.2.2.1] at h6
    exact absurd h6 (by decide +kernel)
  · obtain ⟨A, hR, -, -, -, -, -, h7, -, -, h10⟩ := key _ h
    have he : A.effects = [junkTell] := by rw [← h10]; decide +kernel
    have ht : A.s.told = gateBase.s.told := by rw [← h7]; decide +kernel
    obtain ⟨T, hT1, hT2⟩ := (gate_kept hR).2.2.2.2.2 junkTell (by rw [he]; exact List.mem_singleton_self _) rfl
    rw [ht] at hT1
    exact hT2 hT1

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
    ((settleWith (patchedSettle gateBase heldOut) gateBase.s gateBase.«at»).1.tasks.getD 0 default).state = TaskHeld ∧
    ((settleWith (patchedSettle gateBase doneOut) gateBase.s gateBase.«at»).1.tasks.getD 0 default).state = TaskDone ∧
    ((settleWith (patchedSettle gateBase doneOut) gateBase.s gateBase.«at»).1.tasks.getD 0 default).«at» = 1 ∧
    (settleWith (patchedSettle gateBase waiterOut) gateBase.s gateBase.«at»).1.agentWaiters = [] ∧
    (settleWith (patchedSettle gateBase waiterOut) gateBase.s gateBase.«at»).2 = [] ∧
    (settleWith (patchedSettle gateBase rowOut) gateBase.s gateBase.«at»).1.rows = [] ∧
    (settleWith (patchedSettle gateBase allocOut) gateBase.s gateBase.«at»).1.lastEffect + 1 = w0.episode ∧
    (settleWith (patchedSettle gateBase ownerOut) gateBase.s gateBase.«at»).1.owner = "L-9/architect" ∧
    (settleWith (patchedSettle gateBase attestsOut) gateBase.s gateBase.«at»).1.attests = false ∧
    (settleWith (patchedSettle gateBase tellOut) gateBase.s gateBase.«at»).2 = [junkTell] := by
  have hr := releaseVerifying_of_none gateBase (by decide +kernel)
  rw [settleWith_patchedSettle_at gateBase heldOut rfl hr,
    settleWith_patchedSettle_at gateBase doneOut rfl hr,
    settleWith_patchedSettle_at gateBase waiterOut rfl hr,
    settleWith_patchedSettle_at gateBase rowOut rfl hr,
    settleWith_patchedSettle_at gateBase allocOut rfl hr,
    settleWith_patchedSettle_at gateBase ownerOut rfl hr,
    settleWith_patchedSettle_at gateBase attestsOut rfl hr,
    settleWith_patchedSettle_at gateBase tellOut rfl hr]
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

/-- info: 'Workflow.Acceptance.Settle.SettleGateFrame.base_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms base_facts
/-- info: 'Workflow.Acceptance.Settle.SettleGateFrame.base_still' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms base_still
/-- info: 'Workflow.Acceptance.Settle.SettleGateFrame.gate_chain' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_chain
/-- info: 'Workflow.Acceptance.Settle.SettleGateFrame.gate_later' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_later
/-- info: 'Workflow.Acceptance.Settle.SettleGateFrame.gate_kept' depends on axioms: [propext] -/
#guard_msgs in #print axioms gate_kept
/-- info: 'Workflow.Acceptance.Settle.SettleGateFrame.chain_rejects' depends on axioms: [propext] -/
#guard_msgs in #print axioms chain_rejects
/--
info: 'Workflow.Acceptance.Settle.SettleGateFrame.planted_moves_rejected' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms planted_moves_rejected
/--
info: 'Workflow.Acceptance.Settle.SettleGateFrame.planted_passes_rejected' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms planted_passes_rejected
/-- info: 'Workflow.Acceptance.Settle.SettleGateFrame.copy_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_facts
/-- info: 'Workflow.Acceptance.Settle.SettleGateFrame.planted_differ' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms planted_differ
/--
info: 'Workflow.Acceptance.Settle.SettleGateFrame.movedOut_rejected' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms movedOut_rejected

end Workflow.Acceptance.Settle.SettleGateFrame
