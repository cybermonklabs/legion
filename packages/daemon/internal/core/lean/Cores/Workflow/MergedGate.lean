import Cores.Workflow.LackingRules
import Cores.Workflow.Rows.EnterExact

/-!
# A task that merges and whose work is on main stands as merged at its gate

LEGION's decision of 2026-12-17 04:13Z (INFRA-3570), after cybermonklabs/legion#9982's review: the spec's R7 and R24
gain "A task that merges and whose own pull request merged to main stands as merged at its merge gate, so its merge
moves the issue to verifying also where the read of its own head lacks one of its inputs" (v104; "to main" and "A merge
into another issue's branch is no merge of the task's work" at v105, 04:15Z). LEGION's decisions of 2026-12-17 23:45Z
for several merges: "on main" is the task's work on main (`onMain`, its last passed head an ancestor of the base
branch's head), and the gate reads the tasks the merging task reads (`reads`), not every other task. LEGION's rule of
23:11Z: the move into the merge takes the merge already made of the task's own pull request
(`onMainByOwnPullRequest`), and the merge ends its task, not the issue: the task is verifying, the issue's move into
verifying, only where every other merging task has merged (`othersMerged`).

Before 04:13Z, such a task waited at the merge's gate forever: the settle's last pass does not return it
(`returnsLacking`: its work on main), its gate needed its own coverage (`passedHeadCurrent` through
`containsAttestationHeads`), which a read that lacks an input never gives, and nothing else moves a task that waits for
attestation at the gate. `Faults/MergedGateWaits.lean` plants that gate. The copy's gate (`mergeAttested`) lets such a
task through wherever each task it reads is done or stands as on main, and the move on takes it to its merge, whose
entry takes the merge already made (`takeMerge`) where the task's own pull request merged to main.

- `mergeAttested_stands`: the statement over a gate (`StandsMergedAtGate`), which the copy's gate meets.
- `gate_frame`: every other case of the gate is as it was: for a task whose work is not on main, the gate opens exactly
  where each task it reads is done or stands as on main and the task's attestation is complete, and wherever the gate
  is read its stepping is the rounds, then the task's ancestry read (`mergeAttested_reads`).
- `merged_never_waits`: from every stepping whose task ids are distinct, a task that waits for attestation at the
  merge's gate, whose work is on main and each other task of which is done or stands as on main, is not held there:
  its wait is left and the move on is the entry of its next place (`MovesFrom`, `Entry`).
- `merged_gate_takes_merge`: the move of such a task whose own pull request merged to main (`MergedAtGate`: its merge
  next, no link holding the close, no hold of the owner's retro) takes the merge already made: the merge ends the task
  (done, or verifying exactly where every other merging task has merged), `take_merge` is emitted, and no start is
  owed. The merge reads the task's own pull request, which the loader reads with every task, so no contract on the
  state's pull request is needed (the contract `GatePullLoaded` of LEGION's decision of 05:01Z is gone);
  `Faults/MergedGateUnloaded.lean` shows that a task whose own pull request the load leaves out owes the merger.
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

/-- The statement over a gate `gate` (the copy's `mergeAttested`, or a planted one): from every stepping, the task at
`ti` whose work is on main passes the gate wherever each task it reads is done or stands as on main, as the gate reads
them after the finish. -/
def StandsMergedAtGate (gate : Stepping → Nat → Bool × Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat),
    onMain ((finishAttested st).s.tasks.getD ti default) = true →
    (∀ u ∈ (finishAttested st).s.tasks, u.id ≠ ((finishAttested st).s.tasks.getD ti default).id →
      reads (finishAttested st).s.tasks ((finishAttested st).s.tasks.getD ti default).id u.id = true →
      inputDone u = true) →
    (gate st ti).1 = true

/-- The copy's gate lets a task whose work is on main through. -/
theorem mergeAttested_stands : StandsMergedAtGate mergeAttested := fun st ti hm ho =>
  (gate_iff st ti).2 (by unfold GateOpensAt GateOpen; exact ⟨ho, Or.inl hm⟩)

/-- Every other case of the gate is as it was: for a task whose work is not on main, the gate opens exactly where each
task it reads is done or stands as on main and the task's attestation is complete; and wherever the gate is read, its
stepping is the rounds, then the task's ancestry read, whatever the task's pull request. -/
theorem gate_frame (st : Stepping) (ti : Nat)
    (hm : onMain ((finishAttested st).s.tasks.getD ti default) = false) :
    ((mergeAttested st ti).1 = true ↔
      (∀ u ∈ (finishAttested st).s.tasks, u.id ≠ ((finishAttested st).s.tasks.getD ti default).id →
        reads (finishAttested st).s.tasks ((finishAttested st).s.tasks.getD ti default).id u.id = true →
        inputDone u = true) ∧
      AttestationComplete (finishAttested st).s ((finishAttested st).s.tasks.getD ti default)) ∧
    (mergeAttested st ti).2 =
      (let F := finishAttested st; queueAttestationRead F F.s (F.s.tasks.getD ti default)) := by
  refine ⟨?_, mergeAttested_reads st ti⟩
  rw [gate_iff]
  unfold GateOpensAt GateOpen
  rw [hm]
  simp only [Bool.false_eq_true, false_or]

/-! ## The task at the gate leaves it -/

/-- The finish keeps each task's id, its work on main and its own pull request: it leaves a task as it was or makes it
done. -/
theorem finishAttested_pull (st : Stepping) (j : Nat) :
    ((finishAttested st).s.tasks.getD j default).id = (st.s.tasks.getD j default).id ∧
    onMain ((finishAttested st).s.tasks.getD j default) = onMain (st.s.tasks.getD j default) := by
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
nothing), whose work is on main (`onMain`, LEGION's decision of 2026-12-17 23:45Z), and each other task of which is
done or stands as on main, is not held. Its pass is let through, its wait is left, and the move on is the entry of its
next place, its merge (`MovesFrom`: `Entry` at its place plus one, which takes the merge already made, `takeMerge`,
where the task's own pull request merged to main and no link holds the issue's close, doc.go "To enter a place"). The
task does not wait at the gate again. -/
theorem merged_never_waits (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation)
    (hs : (x.s.tasks.getD j default).state ≠ TaskPassed)
    (hm : onMain (x.s.tasks.getD j default) = true)
    (ho : ∀ u ∈ x.s.tasks, u.id ≠ (x.s.tasks.getD j default).id → inputDone u = true) :
    (passAttested x j).1 = false ∧
      (passAttested x j).2.s.tasks.getD j default = { x.s.tasks.getD j default with wait := "" } ∧
      MovesFrom x.s (passAttested x j).2 j c n w (moveOn x j c n w).s (moveOn x j c n w).effects := by
  obtain ⟨h1, h2⟩ := passAttested_waiting x j hj ha (by unfold waitsAttestation; rw [hw]; rfl) hs
  obtain ⟨hid, hpull⟩ := finishAttested_pull x j
  have hg : GateOpensAt x j := by
    unfold GateOpensAt GateOpen
    refine ⟨?_, Or.inl (hpull.trans hm)⟩
    rw [hid]
    exact fun u hu hne _ => finishAttested_others x _ ho u hu hne
  have hf : (passAttested x j).1 = false := by
    cases h : (passAttested x j).1
    · rfl
    · exact absurd hg (h1.mp h).2
  exact ⟨hf, h2 hf, moveOn_moves x j c n w (passAttested_attests x j) hj hN hf⟩

/-! ## The merge already made is taken at once, from the task's own pull request -/

/-- Writing a task over its own slot leaves `othersMerged` of it as it was: the slot is the one `othersMerged` skips. -/
theorem othersMerged_set (ts : List Task) (i : Nat) (v : Task) (h : (ts.getD i default).id = v.id) :
    othersMerged (ts.set i v) v = othersMerged ts v := by
  unfold othersMerged
  congr 1
  induction ts generalizing i with
  | nil => rfl
  | cons u us ih =>
    cases i with
    | zero =>
      simp only [List.getD_cons_zero] at h
      simp [h]
    | succ k =>
      simp only [List.getD_cons_succ] at h
      simp only [List.set_cons_succ, List.all_cons]
      rw [ih k h]

/-- `othersMerged` reads only the task's id and line. -/
theorem othersMerged_congr (ts : List Task) {v w : Task} (hid : v.id = w.id) (hl : v.line = w.line) :
    othersMerged ts v = othersMerged ts w := by
  unfold othersMerged merges
  rw [hid, hl]

/-- The case of the task at `j` of `x` that waits for attestation at its merge's gate, whose work is on main (`onMain`,
the gate) and whose own pull request merged to main (`onMainByOwnPullRequest`, the merge already made, LEGION's rule of
2026-12-17 23:11Z), each other task done or standing as on main: distinct task ids on a plan that attests; the place
after its last step is its merge; no link holds the issue's close (`closeHeld`); no hold of the owner's retro applies
at the merge (`retroHoldOf`, which an entry reads before it takes a merge); and the merger's agent is free, which the
state says by knowing its running agents, holding none and recording no wait (`agentBusy_of_none`). Since LEGION's
merger-agent rule of 2026-12-18 (agreed 03:02Z) a merge waits for its merger's agent as any step waits for its own, so
a busy agent holds the entry in a wait and the take comes with the hand-off that follows
(`AwaitAgentRepeat.owes_merging`). -/
def MergedAtGate (x : Stepping) (j : Nat) : Prop :=
  let T := x.s.tasks.getD j default
  j < x.s.tasks.length ∧ (x.s.tasks.map (·.id)).Nodup ∧ x.s.attests = true ∧ GateRead T ∧
    T.wait = WaitAttestation ∧ T.state ≠ TaskPassed ∧ onMain T = true ∧ onMainByOwnPullRequest T = true ∧
    (∀ u ∈ x.s.tasks, u.id ≠ T.id → inputDone u = true) ∧ x.s.closeHeld = false ∧
    (stepAt T (T.«at» + 1)).1.phase = Merging ∧
    (retroHoldOf x.s { { T with wait := "" } with «at» := T.«at» + 1 }).2 = false ∧
    (passAttested x j).2.s.runningAgentsKnown = true ∧ (passAttested x j).2.s.runningAgents = [] ∧
    (passAttested x j).2.s.agentWaiters = []

instance (x : Stepping) (j : Nat) : Decidable (MergedAtGate x j) := by unfold MergedAtGate; infer_instance

/-- What the move of such a task through the gate does: the merge ends the task, verifying (the issue's move into
verifying) exactly where every other merging task of the stepping it moves from has merged, else done (LEGION's rule
of 2026-12-17 23:11Z); the move takes the merge already made of the task's own pull request (`take_merge` naming the
task and its own pull request's repository and number); and the state owes nothing it did not owe before: no merger
start is owed. -/
def TakesMerge (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord) : Prop :=
  let T := x.s.tasks.getD j default
  ((moveOn x j c n w).s.tasks.getD j default).state =
      (if othersMerged (passAttested x j).2.s.tasks T then TaskVerifying else TaskDone) ∧
    (∃ f ∈ (moveOn x j c n w).effects, f.kind = EffectTakeMerge ∧ f.step.task = T.id ∧
      f.merge = { repo := T.pullRepo, number := T.pullNumber }) ∧
    ∀ o ∈ (moveOn x j c n w).s.owed, o ∈ x.s.owed

instance (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord) : Decidable (TakesMerge x j c n w) := by
  unfold TakesMerge; infer_instance

/-- The gate that lets such a task through takes the merge: from every stepping (the settle's own at the task's move
among them, `settleAt`), the move on (`moveOn`) ends the task as `TakesMerge` says, emits `take_merge` of its own pull
request, and owes no start: the merger is not started for a merge already made (LEGION's decision of 2026-12-17
05:01Z). The merge reads the task's own pull request, which the loader reads with every task, so the statement needs no
contract on the state's pull request (the event task's). `Faults/MergedGateUnloaded.lean` shows a task whose own pull
request the load leaves out owes the merger.

The gate's input says the merger's agent is free: the state knows its running agents, holds none and records no wait,
so `agentBusy_of_none` discharges the entry's reading. Since LEGION's merger-agent rule of 2026-12-18 (agreed 03:02Z)
a merge waits for its merger's agent as any step waits for its own, so a busy agent holds the entry in a wait
instead, and the take comes with the hand-off that follows (`AwaitAgentRepeat.owes_merging`). -/
theorem merged_gate_takes_merge (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (h : MergedAtGate x j) : TakesMerge x j c n w := by
  obtain ⟨hj, hN, ha, hr, hw, hs, hom, hm, ho, hc, hmerge, hhold, hk, hra, hwt⟩ := h
  have hfree := agentBusy_of_none hk hra hwt
  show _ ∧ _ ∧ _
  generalize hT : x.s.tasks.getD j default = T at hr hw hs hom hm ho hmerge hhold ⊢
  have hm' : T.pullState = PullRequestMerged ∧ T.pullMergedIntoIssueBase = false := by
    unfold onMainByOwnPullRequest at hm
    simpa using hm
  have hwx : waitsAttestation (x.s.tasks.getD j default) = true := by
    unfold waitsAttestation
    rw [hT, hw]
    rfl
  obtain ⟨hf, hB, hMF⟩ := merged_never_waits x j c n w hj hN ha (hT ▸ hw) (hT ▸ hs) (hT ▸ hom) (hT ▸ ho)
  rw [hT] at hB
  have hpf := passAttested_passedFrom x j ha hwx hf
  have hP := (roundsFrame_gateRead x j).1.1
  unfold Keeps4 at hP
  have hBdef : (passAttested x j).2.s = { (gateRead x j).s with
      tasks := (gateRead x j).s.tasks.set j { (gateRead x j).s.tasks.getD j default with wait := "" } } := by
    rw [hpf]
    unfold passedFrom
    rw [ite_eq_left (hT ▸ hr)]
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
  have hph : (stepAt { { T with wait := "" } with «at» := T.«at» + 1 } (T.«at» + 1)).1.phase = Merging := hmerge
  have hout := h5 (by rw [hrh]; exact hhold)
    (by
      unfold childrenHold
      simp [hm'.1, hm'.2])
    (by rw [hph]; decide)
    (by exact agentBusy_of_none (by exact hk) (by exact hra) (by exact hwt) _ _ _)
    (by
      rw [hph]
      unfold takesMergeAtMove onMainByOwnPullRequest
      split <;> simp [hcl, hm'.1, hm'.2, hc])
  obtain ⟨hs', he'⟩ := hout
  have hid : ((passAttested x j).2.s.tasks.getD j default).id = T.id := by rw [hB]
  refine ⟨?_, ?_, ?_⟩
  · rw [hs']
    simp only [List.getD_eq_getElem?_getD, List.getElem?_set_self hlen, Option.getD_some]
    have key : ∀ W : Task, W.id = T.id → W.line = T.line →
        othersMerged ((passAttested x j).2.s.tasks.set j W) W = othersMerged (passAttested x j).2.s.tasks T :=
      fun W h1 h2 => by
        rw [othersMerged_set _ _ _ (by rw [hid, h1])]
        exact othersMerged_congr _ h1 h2
    rw [key]
    all_goals first | rfl | (split <;> rfl)
  · rw [he']
    refine ⟨_, List.mem_append_left _ (List.mem_append_right _ (List.mem_singleton_self _)), rfl, rfl, ?_⟩
    split <;> rfl
  · intro o ho'
    rw [hs'] at ho'
    simp only [List.mem_filter] at ho'
    rw [← how]
    exact ho'.1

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
