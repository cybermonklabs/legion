import Cores.Workflow.LackingRules
import Cores.Workflow.Rows.EnterExact

/-!
# A task that merges and whose own pull request merged to main stands as merged at its gate

LEGION's decision of 2026-12-17 04:13Z (INFRA-3570), after cybermonklabs/legion#9982's review: the spec's R7 and R24
gain "A task that merges and whose own pull request merged to main stands as merged at its merge gate, so its merge
moves the issue to verifying also where the read of its own head lacks one of its inputs" (v104; "to main" and "A merge
into another issue's branch is no merge of the task's work" at v105, 04:15Z).

Before it, such a task waited at the merge's gate forever: the settle's last pass does not return it (`returnsLacking`:
its own pull request merged), its gate needed its own coverage (`passedHeadCurrent` through `containsAttestationHeads`),
which a read that lacks an input never gives, and nothing else moves a task that waits for attestation at the gate.
`Faults/MergedGateWaits.lean` plants that gate. The copy's gate (`mergeAttested`) now lets such a task through wherever
each other task is done or stands as on main, and the move on takes it to its merge, whose entry takes the merge already
made (`takeMerge`) where the issue's pull request merged to main.

- `mergeAttested_stands`: the statement over a gate (`StandsMergedAtGate`), which the copy's gate meets.
- `gate_frame`: every other case of the gate is as it was: for a task whose own pull request did not merge to main, the
  gate opens exactly where each other task is done or stands as on main and the task's attestation is complete, and
  wherever the gate is read its stepping is the rounds, then the task's ancestry read (`mergeAttested_reads`).
- `merged_never_waits`: from every stepping whose task ids are distinct, a task that waits for attestation at the
  merge's gate, whose own pull request merged to main and each other task of which is done or stands as on main, is not
  held there: its wait is left and the move on is the entry of its next place (`MovesFrom`, `Entry`).
- `merged_gate_takes_merge`: under the loader's contract on a `Settle`'s state (`GatePullLoaded`, LEGION's decision of
  2026-12-17 05:01Z: a task at its merge's gate has its own pull request loaded), the move of such a task (`MergedAtGate`:
  its merge next, no link holding the close, no hold of the owner's retro) takes the merge already made: the task is
  verifying, `take_merge` is emitted, and no start is owed. Since LEGION's decision of 2026-12-18 01:51Z the move reads
  the moving task's own pull request (`takesMergeAtMove s t`), so the take holds with the contract broken too:
  `Witnesses/MergedGateUnloaded.lean` (`unloaded_takes_merge`), which before that rule was the planted fault showing
  the contract was needed.
- `revoke_skips_merged`: the second question of the review (its B5): a task that stands as on main, which holds no task
  that needs it (`inputDone`), is never returned by the revoke (`returnInputs`): `revocable` is false for it
  (`revocable_false_of_standsOnMain`), and the return of a failure's inputs leaves it as it was, over every stepping
  whose tasks keep the rows' contract and every list of the state's task ids. `merged_outside_stands` (LackingRules)
  is the same for the settle's last pass.
-/

namespace Workflow

namespace MergedGate

open Rows Rows.EnterExact SettleAttest LackingRules

set_option linter.unusedSimpArgs false

/-! ## The merge's gate -/

/-- A task whose own pull request merged to main passes its gate when the other tasks
are done or on main and it has no pending auxiliary run (`workflow/attest.go:901–905`). -/
def StandsMergedAtGate (gate : Stepping → Nat → Bool × Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat),
    let F := finishAttested st
    let (t, found) := taskOf F.s.tasks (F.s.tasks.getD ti default).id
    found = true → merges t = true → onMainByOwnPullRequest t = true →
    gateInputsReady F.s.tasks t = true → auxiliaryPending F.s t.id 0 = false →
    (gate st ti).1 = true

/-- The copy's gate lets a task whose own pull request merged to main through. -/
theorem mergeAttested_stands : StandsMergedAtGate mergeAttested := fun st ti found merges_ hm ho hp =>
  (gate_iff st ti).2 ⟨found, merges_, ho, hp, Or.inl (onMain_of_own hm)⟩

/-- Without a merge to main, the gate waits only for tasks it reads and their current
attestations, plus its own auxiliary runs. It still asks for the ancestry read. -/
theorem gate_frame (st : Stepping) (ti : Nat)
    (hm : onMain (taskOf (finishAttested st).s.tasks ((finishAttested st).s.tasks.getD ti default).id).1 = false) :
    ((mergeAttested st ti).1 = true ↔
      (let F := finishAttested st
       let (t, found) := taskOf F.s.tasks (F.s.tasks.getD ti default).id
       found = true ∧ merges t = true ∧ gateInputsReady F.s.tasks t = true ∧
         auxiliaryPending F.s t.id 0 = false ∧ GateCoverage F.s t)) ∧
    (mergeAttested st ti).2 =
      (let F := finishAttested st; let t := F.s.tasks.getD ti default;
        if (mergeGateJudgement F.s t.id).2 then queueGateAttestationRead F F.s t else F) := by
  refine ⟨?_, mergeAttested_reads st ti⟩
  rw [gate_iff]
  unfold GateOpensAt GateOpen
  generalize taskOf (finishAttested st).s.tasks ((finishAttested st).s.tasks.getD ti default).id = found at hm ⊢
  rcases found with ⟨t, ok⟩
  simp only [hm, Bool.false_eq_true, false_or]

/-! ## The task at the gate leaves it -/

/-- The finish keeps each task's id and pull request: it leaves a task as it was or makes it done. -/
theorem finishAttested_pull (st : Stepping) (j : Nat) :
    ((finishAttested st).s.tasks.getD j default).id = (st.s.tasks.getD j default).id ∧
    onMainByOwnPullRequest ((finishAttested st).s.tasks.getD j default) =
      onMainByOwnPullRequest (st.s.tasks.getD j default) := by
  rcases (finishAttested_tasks st).2.2 j with h | ⟨-, h⟩ <;> rw [h] <;> exact ⟨rfl, rfl⟩

/-- A task done or standing as on main before the finish is so after it: the finish makes tasks done and changes no
other task. -/
theorem finishAttested_others (st : Stepping) (id : String)
    (ho : ∀ u ∈ st.s.tasks, u.id ≠ id → inputDone u = true) :
    ∀ u ∈ (finishAttested st).s.tasks, u.id ≠ id → inputDone u = true := by
  intro u hu hne
  obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hu
  have hl := (finishAttested_tasks st).1
  have hi' : i < st.s.tasks.length := by omega
  have hget : (finishAttested st).s.tasks[i] = (finishAttested st).s.tasks.getD i default := by
    simp [List.getD_eq_getElem?_getD, hi]
  rw [hget] at hne ⊢
  rcases (finishAttested_tasks st).2.2 i with h | ⟨-, h⟩
  · rw [h] at hne ⊢
    exact ho _ (getD_mem hi') hne
  · rw [h]
    simp [inputDone, isDone]

/-- From every stepping whose task ids are distinct, on a plan that attests: a task that waits for attestation, as at
the merge's gate (its line merges, its place is its last step, a place of its line after it; elsewhere the pass holds
nothing), whose own pull request merged to main, and each other task of which is done or stands as on main, is not held.
Its pass is let through, its wait is left, and the move on is the entry of its next place, its merge (`MovesFrom`:
`Entry` at its place plus one, which takes the merge already made, `takeMerge`, and moves the issue to verifying where
the issue's pull request merged to main and no link holds its close, doc.go "To enter a place"). The task does not wait
at the gate again. -/
theorem merged_never_waits (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation)
    (hs : (x.s.tasks.getD j default).state ≠ TaskPassed)
    (hm : onMainByOwnPullRequest (x.s.tasks.getD j default) = true)
    (ho : ∀ u ∈ x.s.tasks, u.id ≠ (x.s.tasks.getD j default).id → inputDone u = true)
    (hp : auxiliaryPending (finishAttested x).s ((finishAttested x).s.tasks.getD j default).id 0 = false) :
    (passAttested x j).1 = false ∧
      (passAttested x j).2.s.tasks.getD j default = { x.s.tasks.getD j default with wait := "" } ∧
      MovesFrom x.s (passAttested x j).2 j c n w (moveOn x j c n w).s (moveOn x j c n w).effects := by
  obtain ⟨h1, h2⟩ := passAttested_waiting x j hj ha hw hs
  obtain ⟨hid, hpull⟩ := finishAttested_pull x j
  let F := finishAttested x
  let t := F.s.tasks.getD j default
  have ids := (SettleFrame.whole_finishAttested x).1.2.2.1
  have hlen : F.s.tasks.length = x.s.tasks.length := by
    simpa using congrArg List.length ids
  have hmem : t ∈ F.s.tasks := getD_mem (by rw [hlen]; exact hj)
  have hN' : (F.s.tasks.map (·.id)).Nodup := by rw [ids]; exact hN
  have hfound : (taskOf F.s.tasks t.id).2 = true := by
    unfold taskOf
    rw [Rows.taskIndex_eq]
    cases h : firstIndex t.id (F.s.tasks.map (·.id))
    · exact (Rows.firstIndex_none h (List.mem_map_of_mem hmem)).elim
    · rfl
  have ht : taskOf F.s.tasks t.id = (t, true) := Prod.ext (Rows.taskOf_getD hN' hmem) hfound
  have hr : gateInputsReady F.s.tasks t = true := by
    unfold gateInputsReady
    simp only [Bool.not_eq_true', List.any_eq_false]
    intro u hu
    by_cases hn : u.id = t.id
    · simp [hn]
    · have hd := finishAttested_others x _ ho u hu (by simpa only [hid] using hn)
      simp [gateInputReady, hd]
  have hf : (passAttested x j).1 = false := by
    cases h : (passAttested x j).1
    · rfl
    · obtain ⟨hgate, hclosed⟩ := h1.mp h
      have hmerge : merges t = true := by
        rcases (SettleFrame.whole_finishAttested x).2 j with e | ⟨-, e⟩ <;>
          change merges ((finishAttested x).s.tasks.getD j default) = true <;>
          rw [e] <;> exact hgate.1
      apply False.elim (hclosed ?_)
      unfold GateOpensAt
      change (let (u, found) := taskOf F.s.tasks t.id; found = true ∧ merges u = true ∧ GateOpen F.s u)
      rw [ht]
      exact ⟨rfl, hmerge, hr, hp, Or.inl (onMain_of_own (hpull.trans hm))⟩
  exact ⟨hf, h2 hf, moveOn_moves x j c n w (passAttested_attests x j) hj hN hf⟩

/-! ## The Settle's loader contract: the merge already made is taken at once -/

/-- The loader's contract on the state a `Settle` steps (LEGION's decision of 2026-12-17 05:01Z, INFRA-3570): where a
task waits for attestation at its merge's gate, the state's pull request is that task's own, whether or not another task
is held for its children, so a merge already made is taken at once and no merger start is owed. It is a contract on the
step's input, which the runner's load keeps (`corerun/workflowcore/load.go`), not a rule of the step: the step reads
the merge it takes from the state's pull request (`takesMergeAtMove`). One state holds one pull request, so the
contract holds where at most one task waits at its merge's gate. -/
def GatePullLoaded (s : State) : Prop :=
  ∀ t ∈ s.tasks, GateRead t → t.wait = WaitAttestation →
    s.pullRequest.task = t.id ∧ s.pullRequest.state = t.pullState ∧
      s.pullRequest.mergedIntoIssueBase = t.pullMergedIntoIssueBase

instance (s : State) : Decidable (GatePullLoaded s) := by unfold GatePullLoaded; infer_instance

/-- The case of the task at `j` of `x` that waits for attestation at its merge's gate, whose own pull request merged to
main, each other task done or standing as on main: distinct task ids on a plan that attests; the place after its last
step is its merge; no link holds the issue's close (`closeHeld`); and no hold of the owner's retro applies at the merge
(`retroHoldOf`, which an entry reads before it takes a merge). -/
def MergedAtGate (x : Stepping) (j : Nat) : Prop :=
  let T := x.s.tasks.getD j default
  j < x.s.tasks.length ∧ (x.s.tasks.map (·.id)).Nodup ∧ x.s.attests = true ∧ GateRead T ∧
    T.wait = WaitAttestation ∧ T.state ≠ TaskPassed ∧ onMainByOwnPullRequest T = true ∧
    (∀ u ∈ x.s.tasks, u.id ≠ T.id → inputDone u = true) ∧ x.s.closeHeld = false ∧
    (stepAt T (T.«at» + 1)).1.phase = Merging ∧
    (retroHoldOf x.s { { T with wait := "" } with «at» := T.«at» + 1 }).2 = false
    ∧ auxiliaryPending (finishAttested x).s ((finishAttested x).s.tasks.getD j default).id 0 = false

instance (x : Stepping) (j : Nat) : Decidable (MergedAtGate x j) := by unfold MergedAtGate; infer_instance

/-- What the move of such a task through the gate does: the task is verifying, the move takes the merge already made
(`take_merge`), and the state owes nothing it did not owe before: no merger start is owed. -/
def TakesMerge (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord) : Prop :=
  ((moveOn x j c n w).s.tasks.getD j default).state = TaskVerifying ∧
    (∃ f ∈ (moveOn x j c n w).effects, f.kind = EffectTakeMerge) ∧ ∀ o ∈ (moveOn x j c n w).s.owed, o ∈ x.s.owed

instance (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord) : Decidable (TakesMerge x j c n w) := by
  unfold TakesMerge; infer_instance

private theorem stepsPassed_of_inputDone {u : Task} (h : inputDone u = true) : stepsPassed u = true := by
  unfold inputDone isDone standsOnMain at h
  unfold stepsPassed
  simp only [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at h ⊢
  rcases h with (h | h) | ⟨h, -⟩
  · exact Or.inl (Or.inr h)
  · exact Or.inr h
  · simpa [stepsPassed] using h

/-- Under the loader's contract, the gate that lets such a task through takes the merge: from every stepping (the
settle's own at the task's move among them, `settleAt`, whose state's pull request is the `Settle`'s), the move on
(`moveOn`) leaves the task verifying, emits `take_merge`, and owes no start: the merger is not started for a merge
already made (LEGION's decision of 2026-12-17 05:01Z). Since the take reads the moving task's own pull request (LEGION
2026-12-18 01:51Z) the contract is no longer needed: `Witnesses/MergedGateUnloaded.lean`. -/
theorem merged_gate_takes_merge (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (h : MergedAtGate x j) (hL : GatePullLoaded x.s) : TakesMerge x j c n w := by
  obtain ⟨hj, hN, ha, hr, hw, hs, hm, ho, hc, hmerge, hhold, hp⟩ := h
  generalize hT : x.s.tasks.getD j default = T at hr hw hs hm ho hmerge hhold
  have hTmem : T ∈ x.s.tasks := hT ▸ getD_mem hj
  obtain ⟨-, hpst, hpib⟩ := hL T hTmem hr hw
  have hm' : T.pullState = PullRequestMerged ∧ T.pullMergedIntoIssueBase = false := by
    unfold onMainByOwnPullRequest at hm
    simpa using hm
  obtain ⟨hf, hB, hMF⟩ := merged_never_waits x j c n w hj hN ha
    (hT ▸ hw) (hT ▸ hs) (hT ▸ hm) (hT ▸ ho) hp
  rw [hT] at hB
  have hpf := passAttested_passedFrom x j ha (hT ▸ hw) hf
  have hP := (roundsFrame_gateRead x j).1.1
  unfold Keeps4 at hP
  have hBdef : (passAttested x j).2.s = { (gateRead x j).s with
      tasks := (gateRead x j).s.tasks.set j { (gateRead x j).s.tasks.getD j default with wait := "" } } := by
    rw [hpf]
    unfold passedFrom
    rw [ite_eq_left (hT ▸ hr)]
  have hpr : (passAttested x j).2.s.pullRequest = x.s.pullRequest := by
    rw [hBdef]; show (gateRead x j).s.pullRequest = _; rw [hP]
  have hcl : (passAttested x j).2.s.closeHeld = x.s.closeHeld := by
    rw [hBdef]; show (gateRead x j).s.closeHeld = _; rw [hP]
  have how : (passAttested x j).2.s.owed = x.s.owed := by
    rw [hBdef]; show (gateRead x j).s.owed = _; rw [hP]
  have hrh : ∀ t, retroHoldOf (passAttested x j).2.s t = retroHoldOf x.s t := by
    intro t
    rw [hBdef]
    show retroHoldOf (gateRead x j).s t = _
    rw [hP]
    rfl
  have hlen : j < (passAttested x j).2.s.tasks.length := by
    have := (SettleFrame.passAttested_frame x j).1.1.2.2.1
    rw [← List.length_map (f := (·.id)), this, List.length_map]
    exact hj
  have hnot : ¬ (T.«at» + 1 > Int64.ofNat T.line.length) := by
    intro hgt
    have hsa : stepAt T (T.«at» + 1) = (default, false) := by
      unfold stepAt
      simp [hgt]
    rw [hsa] at hmerge
    exact absurd hmerge (by decide)
  obtain ⟨-, hE⟩ := hMF
  rw [hB] at hE
  have hE' := hE hnot
  unfold Entry at hE'
  dsimp only at hE'
  obtain ⟨-, -, -, -, h5, -, -⟩ := hE'
  let U : Task := { { T with wait := "" } with «at» := T.«at» + 1 }
  let B := Leaves (passAttested x j).2 T.id T.«at»
  let waiting := if HoldPoint U then { U with retroHeldTold := [] } else U
  let working : State := { B.s with tasks := B.s.tasks.set j waiting }
  have hph : (stepAt U U.«at»).1.phase = Merging := hmerge
  have hclose : working.closeHeld = false := hcl.trans hc
  have hmain : onMainByOwnPullRequest U = true := hm
  have hmain' : onMainByOwnPullRequest waiting = true := by
    dsimp only [waiting]
    split <;> exact hmain
  have htake : takesMergeAtMove working waiting = true := by
    simp [takesMergeAtMove, hmain', hclose]
  have hskip : startsNoMerger working U = true := by
    simp [startsNoMerger, takesMergeAtMove, hmain, hclose]
  have hout := h5 (by show (retroHoldOf (passAttested x j).2.s _).2 = false; rw [hrh]; exact hhold)
    (by
      unfold childrenHold
      simp [childrenAreTaskInputs, mergedToMain, Leaves, hpr, hpst, hpib, hm'.1, hm'.2])
    (by rw [hph]; decide)
    (by
      intro hb
      change AgentBusy working U (stepAt U U.«at»).1 _ at hb
      simp [AgentBusy, AgentBusyUnder, hph, hskip] at hb)
    (by
      change ((stepAt U U.«at»).1.phase == Merging && takesMergeAtMove working waiting) = true
      simp [hph, htake])
  have hgate : (gateRead x j).s.tasks = (finishAttested x).s.tasks :=
    (roundsFrame_gateRead x j).2.trans (SettleAttest.finishAttested_tasks x).symm
  have hgateId : ((gateRead x j).s.tasks.getD j default).id = T.id := by
    rw [hgate, (finishAttested_pull x j).1, hT]
  have hwaitingId : waiting.id = T.id := by
    dsimp only [waiting]
    split <;> rfl
  have hlast : lastToFinish working.tasks waiting.id = true := by
    suffices hn : (working.tasks.any fun u => u.id != waiting.id && !stepsPassed u) = false by
      simp [lastToFinish, hn]
    apply Bool.eq_false_iff.mpr
    intro hbad
    obtain ⟨u, hu, hbad⟩ := List.any_eq_true.mp hbad
    simp only [Bool.and_eq_true, bne_iff_ne, hwaitingId] at hbad
    obtain ⟨hne, hnotPassed⟩ := hbad
    change u ∈ B.s.tasks.set j waiting at hu
    rcases List.mem_or_eq_of_mem_set hu with hu | rfl
    · change u ∈ (passAttested x j).2.s.tasks at hu
      rw [hBdef] at hu
      change u ∈ (gateRead x j).s.tasks.set j { (gateRead x j).s.tasks.getD j default with wait := "" } at hu
      rcases List.mem_or_eq_of_mem_set hu with hu | rfl
      · rw [hgate] at hu
        have hpassed := stepsPassed_of_inputDone (finishAttested_others x T.id ho u hu hne)
        simp [hpassed] at hnotPassed
      · exact hne hgateId
    · exact hne hwaitingId
  obtain ⟨hs', he'⟩ := hout
  refine ⟨?_, ?_, ?_⟩
  · rw [hs']
    change ((B.s.tasks.set j
      { waiting with state := if lastToFinish working.tasks waiting.id then TaskVerifying else TaskDone }).getD
        j default).state = TaskVerifying
    have hlenB : j < B.s.tasks.length := hlen
    simp only [hlast, ↓reduceIte, List.getD_eq_getElem?_getD, List.getElem?_set_self hlenB, Option.getD_some]
  · rw [he']
    exact ⟨_, List.mem_append_left _ (List.mem_append_right _ (List.mem_singleton_self _)), rfl⟩
  · intro o ho'
    rw [hs'] at ho'
    simp only [List.mem_filter] at ho'
    rw [← how]
    exact ((Leaves_owed _ _ _ o).1 ho'.1).1

/-! ## The revoke never returns a task that stands as on main -/

/-- A task that stands as on main is not revocable. -/
theorem revocable_false_of_standsOnMain {X : Task} (h : standsOnMain X = true) : revocable X = false := by
  unfold standsOnMain at h
  unfold revocable
  simp only [Bool.and_eq_true] at h
  simp [h.2]

/-- One input's step of the revoke (`returnStep`, the body of `returnInputs`) keeps the rows' contract and the tasks'
ids, and leaves a task that is not revocable as it was. -/
theorem returnStep_keeps (base : FailedInput) (carried : Handoff) (b : Stepping) (a : String) (hc : Contract b.s)
    (ha : a ∈ b.s.tasks.map (·.id)) (j : Nat) (hs : revocable (b.s.tasks.getD j default) = false) :
    Contract (returnStep base carried b a).s ∧
      (returnStep base carried b a).s.tasks.map (·.id) = b.s.tasks.map (·.id) ∧
      (returnStep base carried b a).s.tasks.getD j default = b.s.tasks.getD j default := by
  obtain ⟨hk, hid⟩ := taskIndex_mem ha
  unfold returnStep
  split
  · exact ⟨hc, rfl, rfl⟩
  · rename_i hg
    generalize hX : b.s.tasks.getD (taskIndex b.s.tasks a).1 default = X at hg hid ⊢
    simp only [Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, not_or] at hg
    obtain ⟨hrev, h0⟩ := hg
    have hXmem : X ∈ b.s.tasks := hX ▸ getD_mem hk
    have hstep := (lastImplementation_spec X (hc.2.2 _ hXmem)).1 h0
    obtain ⟨ha', hrr, hm⟩ := hc.2.1 _ hXmem _ (mem_of_stepAt hstep.2) hstep.2
    obtain ⟨hlen, hothers, hkey, -, -, -⟩ := returnInput_spec b a (lastImplementation X)
      { base with input := a, head := X.passedHead } carried (taskIndex b.s.tasks a).1 rfl hk (hX ▸ hid)
      (hX ▸ ha') (hX ▸ hrr) (hX ▸ hm)
    have hjk : j ≠ (taskIndex b.s.tasks a).1 := by
      intro hjk
      rw [hjk, hX] at hs
      exact hrev hs
    have hc' := contract_congr hc hlen fun i hi => by
      by_cases hik : i = (taskIndex b.s.tasks a).1
      · rw [hik]
        have hk' := hkey
        rw [hX] at hk'
        simp only [key, Prod.mk.injEq] at hk'
        rw [hX]
        exact ⟨hk'.1, hk'.2.2.2⟩
      · rw [hothers i hik]
        exact ⟨rfl, rfl⟩
    exact ⟨hc'.1, hc'.2, hothers j hjk⟩

/-- The revoke never returns a task that stands as on main (the review's B5): from every stepping whose tasks keep the
rows' contract, for every list of the state's task ids (a failure's failed inputs, `failedInputs`, are task ids), the
return of the inputs (`returnInputs`, which `returnAttested` runs) leaves such a task as it was, though it already let
the tasks that need it go on (`inputDone`). It leaves every task that is not revocable so, the task that stands as on
main among them (`revocable_false_of_standsOnMain`). -/
theorem revoke_skips_merged (st : Stepping) (ids : List String) (base : FailedInput) (carried : Handoff)
    (hc : Contract st.s) (hin : ∀ id ∈ ids, id ∈ st.s.tasks.map (·.id)) (j : Nat)
    (hs : standsOnMain (st.s.tasks.getD j default) = true) :
    (returnInputs st ids base carried).s.tasks.getD j default = st.s.tasks.getD j default := by
  have hrev := revocable_false_of_standsOnMain hs
  rw [returnInputs_foldl]
  suffices h : ∀ (l : List String) (b : Stepping), (∀ id ∈ l, id ∈ st.s.tasks.map (·.id)) → Contract b.s →
      b.s.tasks.map (·.id) = st.s.tasks.map (·.id) → b.s.tasks.getD j default = st.s.tasks.getD j default →
      (l.foldl (returnStep base carried) b).s.tasks.getD j default = st.s.tasks.getD j default from
    h ids st hin hc rfl rfl
  intro l
  induction l with
  | nil => intro b _ _ _ hb; exact hb
  | cons a rest ih =>
    intro b hl hcb hids hb
    rw [List.foldl_cons]
    have ha : a ∈ b.s.tasks.map (·.id) := by rw [hids]; exact hl a List.mem_cons_self
    obtain ⟨h1, h2, h3⟩ := returnStep_keeps base carried b a hcb ha j (by rw [hb]; exact hrev)
    exact ih _ (fun id hid => hl id (List.mem_cons_of_mem _ hid)) h1 (h2.trans hids) (h3.trans hb)

/-- info: 'Workflow.MergedGate.mergeAttested_stands' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mergeAttested_stands
/-- info: 'Workflow.MergedGate.gate_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_frame
/-- info: 'Workflow.MergedGate.merged_never_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_never_waits
/--
info: 'Workflow.MergedGate.merged_gate_takes_merge' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms merged_gate_takes_merge
/-- info: 'Workflow.MergedGate.revocable_false_of_standsOnMain' depends on axioms: [propext] -/
#guard_msgs in #print axioms revocable_false_of_standsOnMain
/-- info: 'Workflow.MergedGate.revoke_skips_merged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms revoke_skips_merged

end MergedGate

end Workflow
