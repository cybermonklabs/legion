import Cores.Workflow.SettleAttest
import Cores.Workflow.Rows.EnterExact
set_option maxErrors 100000

/-!
# A serial move through a merged task's open gate

A full settle has no member's take. The gate can then let a task through even when its last step was part of a group.
-/

namespace Workflow.MergedGate

open Workflow Rows Rows.EnterExact SettleAttest

set_option linter.unusedSimpArgs false
/-! ## The merge's gate -/

/-- The statement over a gate `gate` (the copy's `mergeAttested`, or a planted one): from every stepping, the task at
`ti` whose own pull request merged to main passes the gate wherever each other task is done or stands as on main, as the
gate reads them after the finish. -/
def StandsMergedAtGate (gate : Stepping → Nat → Bool × Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat),
    onMainByOwnPullRequest ((finishAttested st).s.tasks.getD ti default) = true →
    (∀ u ∈ (finishAttested st).s.tasks, u.id ≠ ((finishAttested st).s.tasks.getD ti default).id →
      inputDone u = true) →
    (gate st ti).1 = true

/-- The copy's gate lets a task whose own pull request merged to main through. -/
theorem mergeAttested_stands : StandsMergedAtGate mergeAttested := fun st ti hm ho =>
  (gate_iff st ti).2 (by unfold GateOpensAt GateOpen; exact ⟨ho, Or.inl (onMain_of_own hm)⟩)

/-- Every other case of the gate is as it was: for a task whose own pull request did not merge to main (it is open,
closed, or merged into another issue's branch), the gate opens exactly where each other task is done or stands as on
main and the task's attestation is complete; and wherever the gate is read, its stepping is the rounds, then the task's
ancestry read, whatever the task's pull request. -/
theorem gate_frame (st : Stepping) (ti : Nat)
    (hm : onMain ((finishAttested st).s.tasks.getD ti default) = false) :
    ((mergeAttested st ti).1 = true ↔
      (∀ u ∈ (finishAttested st).s.tasks, u.id ≠ ((finishAttested st).s.tasks.getD ti default).id →
        inputDone u = true) ∧
      AttestationComplete (finishAttested st).s ((finishAttested st).s.tasks.getD ti default)) ∧
    (mergeAttested st ti).2 =
      (let F := finishAttested st; queueAttestationRead F F.s (F.s.tasks.getD ti default)) := by
  refine ⟨?_, by rw [mergeAttested_reads]; simp only [hm, Bool.false_eq_true, ↓reduceIte]⟩
  rw [gate_iff]
  unfold GateOpensAt GateOpen
  rw [hm]
  simp only [Bool.false_eq_true, false_or]

/-! ## The task at the gate leaves it -/

/-- The finish keeps each task's id and pull request: it leaves a task as it was or makes it done. -/
theorem finishAttested_pull (st : Stepping) (j : Nat) :
    ((finishAttested st).s.tasks.getD j default).id = (st.s.tasks.getD j default).id ∧
    onMainByOwnPullRequest ((finishAttested st).s.tasks.getD j default) =
      onMainByOwnPullRequest (st.s.tasks.getD j default) := by
  rcases (finishAttested_tasks st).2.2 j with h | h <;> rw [h] <;> exact ⟨rfl, rfl⟩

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
  rcases (finishAttested_tasks st).2.2 i with h | h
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
private theorem gate_opens_after_merged {x : Stepping} {j : Nat}
    (hm : onMainByOwnPullRequest (x.s.tasks.getD j default) = true)
    (ho : ∀ u ∈ x.s.tasks, u.id ≠ (x.s.tasks.getD j default).id → inputDone u = true) :
    GateOpensAt x j := by
  obtain ⟨hid, hpull⟩ := finishAttested_pull x j
  unfold GateOpensAt GateOpen
  refine ⟨?_, Or.inl (onMain_of_own (hpull.trans hm))⟩
  rw [hid]
  exact finishAttested_others x _ ho

theorem merged_never_waits_serial (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation)
    (hs : (x.s.tasks.getD j default).state ≠ TaskPassed)
    (hm : onMainByOwnPullRequest (x.s.tasks.getD j default) = true)
    (ho : ∀ u ∈ x.s.tasks, u.id ≠ (x.s.tasks.getD j default).id → inputDone u = true)
    (hTake : x.group = none) :
    (passAttested x j).1 = false ∧
      (passAttested x j).2.s.tasks.getD j default = { x.s.tasks.getD j default with wait := "" } ∧
      MovesFrom x.s (passAttested x j).2 j c n w (moveOn x j c n w).s (moveOn x j c n w).effects := by
  obtain ⟨h1, h2⟩ := passAttested_waiting x j hj ha hw hs
  have hg := gate_opens_after_merged hm ho
  have hf : (passAttested x j).1 = false := by
    cases h : (passAttested x j).1
    · rfl
    · exact absurd hg (h1.mp h).2
  refine ⟨hf, h2 hf, ?_⟩
  simpa only [hTake, Option.isSome_none, Bool.false_eq_true, ↓reduceIte] using
    (moveOn_moves x j c n w (passAttested_attests x j) hj hN hf)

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

instance (x : Stepping) (j : Nat) : Decidable (MergedAtGate x j) := by unfold MergedAtGate; infer_instance

/-- What the move of such a task through the gate does: the task is verifying, the move takes the merge already made
(`take_merge`), and the state owes nothing it did not owe before: no merger start is owed. -/
def TakesMerge (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord) : Prop :=
  ((moveOn x j c n w).s.tasks.getD j default).state = TaskVerifying ∧
    (∃ f ∈ (moveOn x j c n w).effects, f.kind = EffectTakeMerge) ∧ ∀ o ∈ (moveOn x j c n w).s.owed, o ∈ x.s.owed

instance (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord) : Decidable (TakesMerge x j c n w) := by
  unfold TakesMerge; infer_instance

/-- Under the loader's contract, the gate that lets such a task through takes the merge: from every stepping (the
settle's own at the task's move among them, `settleAt`, whose state's pull request is the `Settle`'s), the move on
(`moveOn`) leaves the task verifying, emits `take_merge`, and owes no start: the merger is not started for a merge
already made (LEGION's decision of 2026-12-17 05:01Z). Since the take reads the moving task's own pull request (LEGION
2026-12-18 01:51Z) the contract is no longer needed: `Witnesses/MergedGateUnloaded.lean`. -/
theorem merged_gate_takes_merge_serial (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (h : MergedAtGate x j) (hL : GatePullLoaded x.s) (hTake : x.group = none) : TakesMerge x j c n w := by
  obtain ⟨hj, hN, ha, hr, hw, hs, hm, ho, hc, hmerge, hhold⟩ := h
  generalize hT : x.s.tasks.getD j default = T at hr hw hs hm ho hmerge hhold
  have hTmem : T ∈ x.s.tasks := hT ▸ getD_mem hj
  obtain ⟨-, hpst, hpib⟩ := hL T hTmem hr hw
  have hm' : T.pullState = PullRequestMerged ∧ T.pullMergedIntoIssueBase = false := by
    unfold onMainByOwnPullRequest at hm
    simpa using hm
  obtain ⟨hf, hB, hMF⟩ :=
    merged_never_waits_serial x j c n w hj hN ha (hT ▸ hw) (hT ▸ hs) (hT ▸ hm) (hT ▸ ho) hTake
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
  obtain ⟨-, -, -, -, h5, -, -, -⟩ := hE'
  have hph : (stepAt { { T with wait := "" } with «at» := T.«at» + 1 } (T.«at» + 1)).1.phase = Merging := hmerge
  have hgs : (grouped { { T with wait := "" } with «at» := T.«at» + 1 } &&
      isStepPlace { { T with wait := "" } with «at» := T.«at» + 1 } (T.«at» + 1)) = false := by
    cases hs : isStepPlace { { T with wait := "" } with «at» := T.«at» + 1 } (T.«at» + 1)
    · simp
    · exact absurd hph (isStepPlace_eq_true hs).2.2
  have hout := h5 (by show (retroHoldOf (passAttested x j).2.s _).2 = false; rw [hrh]; exact hhold)
    (by
      unfold childrenHold
      simp [Leaves, hpr, hpst, hpib, hm'.1, hm'.2])
    hgs
    (by rw [hph]; decide)
    (fun hb => hb.2.2.1 hph)
    (by
      rw [hph]
      unfold takesMergeAtMove onMainByOwnPullRequest
      split <;> simp [Leaves, hpr, hcl, hpst, hpib, hm'.1, hm'.2, hc])
  obtain ⟨hs', he'⟩ := hout
  refine ⟨?_, ?_, ?_⟩
  · rw [hs']
    simp only [Leaves_tasks, List.getD_eq_getElem?_getD, List.getElem?_set_self hlen, Option.getD_some]
  · rw [he']
    exact ⟨_, List.mem_append_left _ (List.mem_append_right _ (List.mem_singleton_self _)), rfl⟩
  · intro o ho'
    rw [hs'] at ho'
    simp only [List.mem_filter] at ho'
    rw [← how]
    exact ((Leaves_owed _ _ _ o).1 ho'.1).1

/-- In the first attestation pass of `NewSettle`, the stepping at a merged task's open gate does not carry a
member's take. The prior member report can therefore no longer intercept the move to its merge. -/
theorem settlePass_takes_loaded_gate (s : State) (at_ : Core.Time) (j : Nat)
    (hN : (s.tasks.map (·.id)).Nodup) (ha : s.attests = true) (hl : s.lingers = false)
    (hj : j < s.tasks.length) (hmove : MovesOn s (s.tasks.getD j default)) :
    let st : Stepping := { s, effects := [], «at» := at_ }
    let X := settleAt st j
    MergedAtGate X j → GatePullLoaded X.s →
      ((settlePass st).s.tasks.getD j default).state = TaskVerifying ∧
      ∃ f ∈ (settlePass st).effects, f.kind = EffectTakeMerge := by
  let st : Stepping := { s, effects := [], «at» := at_ }
  let X := settleAt st j
  let T := s.tasks.getD j default
  let step := (stepAt T T.«at»).1
  let row := stepRow s T
  let ending := endingOf X.s T step.phase row (entryRun X.s.runs T.id T.«at» step.role).1
  let c := rowHandoff step.phase row
  intro hG hL
  have hTake : X.group = none := settleAt_no_take st j rfl
  have hg := hG
  obtain ⟨hi, hids, hXa, _, hw, hs, hm, ho, -, -, -⟩ := hg
  have hOpen : GateOpensAt X j := gate_opens_after_merged hm ho
  obtain ⟨m, hEffects, hRule⟩ := settle_rule st hN ha hl
  have hTrace := (hRule j hj).2.2.1 hmove (Or.inr hOpen)
  simp only [show (settleAt st j).group = none from hTake, Option.isSome_none, Bool.false_eq_true, ↓reduceIte] at hTrace
  obtain ⟨pre, effects, _, _, _, hmoves, ⟨more, hMore⟩, hDone⟩ := hTrace.2
  have hMerge : TakesMerge X j c ending.1 ending.2 := merged_gate_takes_merge_serial X j c ending.1 ending.2 hG hL hTake
  obtain ⟨hp, -, _⟩ := merged_never_waits_serial X j c ending.1 ending.2 hi hids hXa hw hs hm ho hTake
  have hB := passAttested_passedFrom X j hXa hw hp
  have ha' : (passAttested X j).2.s.attests = s.attests :=
    (passAttested_attests X j).trans (settleAt_attests st j)
  have hFrom := moveOn_moves X j c ending.1 ending.2 ha' hi hids hp
  simp only [hTake, Option.isSome_none, Bool.false_eq_true, ↓reduceIte, hB] at hFrom
  change MovesFrom s (passedFrom X j) j c ending.1 ending.2 pre effects at hmoves
  obtain ⟨hState, hTail⟩ := movesFrom_unique hmoves hFrom
  obtain ⟨hVerifies, ⟨f, hf, hKind⟩, -⟩ := hMerge
  rw [hState] at hDone
  have hTask := hDone.of_ne (by rw [hVerifies]; decide)
  refine ⟨by rw [hTask]; exact hVerifies, f, ?_, hKind⟩
  rw [hEffects, hMore, hTail]
  exact List.mem_append_left _ hf

/-- info: 'Workflow.MergedGate.merged_never_waits_serial' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_never_waits_serial
/-- info: 'Workflow.MergedGate.merged_gate_takes_merge_serial' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_gate_takes_merge_serial
/-- info: 'Workflow.MergedGate.settlePass_takes_loaded_gate' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settlePass_takes_loaded_gate

end Workflow.MergedGate
