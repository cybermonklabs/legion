import Cores.Workflow.MergedGate
import Cores.Workflow.StaleEvidenceRules

/-!
# A task whose work is on main passes its merge's gate whatever the other tasks (INFRA-6532, `mainGate`)

LEGION's decision of 2026-12-18 15:49Z (INFRA-3570), on ProgressProof's `mainGate` (`r5_stuck`): the merge task `m`,
whose own pull request a person merged to main, waits for attestation at its review step for its input `t`, which
passed again at `h1` after a carried re-admission returned it; `t`'s finish waits for `m`'s attestation at `h1`, which
only `m`'s review run again could write, and the rejoin then took no task on main (`!onMain t`). `m`'s work is on main,
so its review step passes as R7 says for work on main: no more work is asked of a merged task, and it moves on and
takes its merge. The copy's gate (`mergeAttested`) lets a task on main through whatever the other tasks (`GateOpen`).
What `t@h1` then needs is the close's (`Cores/Close/Unmerged.lean` on `infra-6532/close-unmerged-head`). Since LEGION's
decision of 2026-12-19 02:28:59Z the waiting rejoin takes a task on main too: at `r5_stuck`, `m`'s join holding `t` at
`h0`, the settle now rejoins `m`, and its review runs again on `t@h1`.

- `mergeAttested_on_main`: the copy's gate lets every task on main through (`StandsOnMainAtGate`), with no hypothesis
  on the other tasks; `standsMerged_of_onMain`: it implies `MergedGate.StandsMergedAtGate`, the statement before.
- `on_main_never_waits`: from every stepping with distinct task ids, a task that waits for attestation whose work is on
  main is not held: its wait is left and its move on is the entry of its next place. `MergedGate.merged_never_waits`
  is its case with the other tasks done and the own pull request merged.
- `on_main_gate_takes_merge`: under the loader's contract (`GatePullLoaded`) such a task whose own pull request merged
  takes the merge already made, whatever the other tasks (`MergedGate.merged_gate_takes_merge` with that hypothesis
  dropped).
- `pass_moves_on_main` and `settle_moves_on_main`: **its next move**: one `settlePass` moves every task on main that
  waits for attestation where its work stands and its join is ready (`WaitsSettled`), and that the waiting rejoin
  spares (`RejoinSpares`: since LEGION 2026-12-19 02:28:59Z the waiting rejoin takes a task on main too): its step
  ends and it moves on (`MovedOn`); the whole settle ends the step of every such task whose join the rerun of the done
  attesters, the first step of each pass, leaves ready (the rerun can take a need of it:
  `StaleEvidence.settle_waits_on_rerun_need`). Its gate is read open at its move because the settle writes no task's
  own pull request or on-main fact (`settleAt_onMain`). Without the spare both are false
  (`Faults/MainGateStalls.lean`, `old_moves_false`: at `stuck` the copy rejoins `m`, its join holding `t` at `h0`).
-/

namespace Workflow

namespace MainGate

open SettleAttest SettleFrame MergedGate Rows Rows.EnterExact LackingRules

/-! ## The gate -/

/-- A task made done or kept by the finish is on main exactly where it was. -/
theorem onMain_doneOrSame {x y : Task} (h : DoneOrSame x y) : onMain y = onMain x := by
  rcases h with rfl | ⟨-, rfl⟩ <;> rfl

theorem finishAttested_onMain (st : Stepping) (j : Nat) :
    onMain ((finishAttested st).s.tasks.getD j default) = onMain (st.s.tasks.getD j default) :=
  onMain_doneOrSame ((whole_finishAttested st).2 j)

/-- The statement over a gate: from every stepping, the task at `ti` whose work is on main (`onMain`), as the gate reads
it after the finish, passes the gate, whatever the other tasks. -/
def StandsOnMainAtGate (gate : Stepping → Nat → Bool × Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat), onMain ((finishAttested st).s.tasks.getD ti default) = true → (gate st ti).1 = true

/-- **The copy's gate lets every task on main through** (LEGION 2026-12-18 15:49Z). -/
theorem mergeAttested_on_main : StandsOnMainAtGate mergeAttested := fun st ti hm =>
  (gate_iff st ti).2 (Or.inl hm)

/-- The statement is stronger than the one before it: it reads no other task, and either way of reaching main. -/
theorem standsMerged_of_onMain {gate : Stepping → Nat → Bool × Stepping} (h : StandsOnMainAtGate gate) :
    StandsMergedAtGate gate := fun st ti hm _ => h st ti (onMain_of_own hm)

/-! ## The task at the gate leaves it -/

/-- **A task on main is not held**: from every stepping whose task ids are distinct, on a plan that attests, a task
that waits for attestation (as at its merge's gate) whose work is on main, whatever the other tasks, has its pass let
through, its wait left, and its move on is the entry of its next place, its merge (`MovesFrom`). -/
theorem on_main_never_waits (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation)
    (hs : (x.s.tasks.getD j default).state ≠ TaskPassed)
    (hm : onMain (x.s.tasks.getD j default) = true) :
    (passAttested x j).1 = false ∧
      (passAttested x j).2.s.tasks.getD j default = { x.s.tasks.getD j default with wait := "" } ∧
      MovesFrom x.s (passAttested x j).2 j c n w (moveOn x j c n w).s (moveOn x j c n w).effects := by
  obtain ⟨h1, h2⟩ := passAttested_waiting x j hj ha hw hs
  have hg : GateOpensAt x j := by
    unfold GateOpensAt GateOpen
    exact Or.inl ((finishAttested_onMain x j).trans hm)
  have hf : (passAttested x j).1 = false := by
    cases h : (passAttested x j).1
    · rfl
    · exact absurd hg (h1.mp h).2
  exact ⟨hf, h2 hf, moveOn_moves x j c n w (passAttested_attests x j) hj hN hf⟩

/-- `MergedGate.MergedAtGate` without its hypothesis on the other tasks: the task at `j` of `x` waits for attestation at
its merge's gate and its own pull request merged to main; distinct task ids on a plan that attests; its merge next, no
link holding the close, no hold of the owner's retro at the merge. -/
def OnMainAtGate (x : Stepping) (j : Nat) : Prop :=
  let T := x.s.tasks.getD j default
  j < x.s.tasks.length ∧ (x.s.tasks.map (·.id)).Nodup ∧ x.s.attests = true ∧ GateRead T ∧
    T.wait = WaitAttestation ∧ T.state ≠ TaskPassed ∧ onMainByOwnPullRequest T = true ∧ x.s.closeHeld = false ∧
    (stepAt T (T.«at» + 1)).1.phase = Merging ∧
    (retroHoldOf x.s { { T with wait := "" } with «at» := T.«at» + 1 }).2 = false

instance (x : Stepping) (j : Nat) : Decidable (OnMainAtGate x j) := by unfold OnMainAtGate; infer_instance

/-- **It takes its merge**: under the loader's contract, the move of a task whose own pull request merged to main,
waiting at its merge's gate, whatever the other tasks, leaves it verifying, emits `take_merge`, and owes no start. -/
theorem on_main_gate_takes_merge (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (h : OnMainAtGate x j) (hL : GatePullLoaded x.s) : TakesMerge x j c n w := by
  obtain ⟨hj, hN, ha, hr, hw, hs, hm, hc, hmerge, hhold⟩ := h
  generalize hT : x.s.tasks.getD j default = T at hr hw hs hm hmerge hhold
  have hTmem : T ∈ x.s.tasks := hT ▸ getD_mem hj
  obtain ⟨-, hpst, hpib⟩ := hL T hTmem hr hw
  have hm' : T.pullState = PullRequestMerged ∧ T.pullMergedIntoIssueBase = false := by
    unfold onMainByOwnPullRequest at hm
    simpa using hm
  obtain ⟨hf, hB, hMF⟩ := on_main_never_waits x j c n w hj hN ha (hT ▸ hw) (hT ▸ hs)
    (by rw [hT]; exact onMain_of_own hm)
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
  have hph : (stepAt { { T with wait := "" } with «at» := T.«at» + 1 } (T.«at» + 1)).1.phase = Merging := hmerge
  have hout := h5 (by rw [hrh]; exact hhold)
    (by
      unfold childrenHold
      simp [hpr, hpst, hpib, hm'.1, hm'.2])
    (by rw [hph]; decide)
    (fun hb => hb.2.2.1 hph)
    (by
      rw [hph]
      unfold takesMergeAtMove
      simp [hpr, hcl, hpst, hpib, hm'.1, hm'.2, hc])
  obtain ⟨hs', he'⟩ := hout
  refine ⟨?_, ?_, ?_⟩
  · rw [hs']
    simp only [List.getD_eq_getElem?_getD, List.getElem?_set_self hlen, Option.getD_some]
  · rw [he']
    exact ⟨_, List.mem_append_left _ (List.mem_append_right _ (List.mem_singleton_self _)), rfl⟩
  · intro o ho'
    rw [hs'] at ho'
    simp only [List.mem_filter] at ho'
    rw [← how]
    exact ho'.1

/-! ## The settle moves it on -/

/-- A review entered again keeps every task but its own as it was. -/
theorem reenter_frame' (x : Stepping) (ti : Nat) (hj : ti < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) :
    Frame ti x (reenterReview x ti) := by
  by_cases hp : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase = Reviewing
  · exact (reenter_frame x ti hj hN hp).1
  · rw [reenterReview_of_not x ti (fun h => hp h.2)]
    exact Frame.refl _ _

/-- One task's settle keeps every other task as it was or makes it done, and keeps the tasks' ids. -/
theorem settleStep_frame (settled : State) (t : Task) (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hj : (taskIndex x.s.tasks t.id).1 < x.s.tasks.length) :
    Frame (taskIndex x.s.tasks t.id).1 x (settleStep settled t x) := by
  have hy := settleBody_yield settled t x
  generalize settleStep settled t x = y at hy
  unfold settleBody at hy
  dsimp only [Id.run, pure, bind] at hy
  generalize taskIndex x.s.tasks t.id = p at hy hj ⊢
  obtain ⟨ti, b⟩ := p
  dsimp only at hy hj ⊢
  repeat' split at hy
  all_goals (injection hy with hy; subst hy)
  all_goals first
    | exact Frame.refl _ _
    | exact (rejoin_frame x ti).1
    | exact (moveOn_frame x ti _ _ _ hj hN).1
    | exact reenter_frame' x ti hj hN

/-- The settle's loop reaches the task at index `n` with the ids kept and every task from `n` on as the finish left it,
or made done. -/
theorem settleAt_from (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    ∀ n, n ≤ (finishAttested st).s.tasks.length →
      (settleAt st n).s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
      ∀ k, n ≤ k → DoneOrSame ((finishAttested st).s.tasks.getD k default) ((settleAt st n).s.tasks.getD k default)
  | 0, _ => by
    have h0 : settleAt st 0 = finishAttested st := by unfold settleAt; simp
    rw [h0]
    exact ⟨(whole_finishAttested st).1.2.2.1, fun _ _ => DoneOrSame.refl _⟩
  | n + 1, h => by
    obtain ⟨hid, hd⟩ := settleAt_from st hN n (by omega)
    have hn : n < (finishAttested st).s.tasks.length := by omega
    rw [settleAt_succ st hn]
    have hids : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := (whole_finishAttested st).1.2.2.1
    have hxN : ((settleAt st n).s.tasks.map (·.id)).Nodup := by rw [hid]; exact hN
    have hxl : n < (settleAt st n).s.tasks.length := by
      rw [length_of_ids hid, ← length_of_ids hids]; exact hn
    have hti : taskIndex (settleAt st n).s.tasks ((finishAttested st).s.tasks.getD n default).id = (n, true) := by
      rw [← getD_id (hid.trans hids.symm) n]
      exact taskIndex_nodup hxN hxl
    have hF := settleStep_frame (finishAttested st).s ((finishAttested st).s.tasks.getD n default) (settleAt st n) hxN
      (by rw [hti]; exact hxl)
    rw [hti] at hF
    exact ⟨hF.1.2.2.1.trans hid, fun k hk => (hd k (by omega)).trans (hF.2 k (by omega))⟩

/-- The settle writes no task's own pull request or on-main fact: when its loop reaches the task at index `j`, that
task is on main exactly where the input's was. -/
theorem settleAt_onMain (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (j : Nat)
    (hj : j < st.s.tasks.length) :
    onMain ((settleAt st j).s.tasks.getD j default) = onMain (st.s.tasks.getD j default) := by
  have hlen : (finishAttested st).s.tasks.length = st.s.tasks.length :=
    length_of_ids (whole_finishAttested st).1.2.2.1
  obtain ⟨-, hd⟩ := settleAt_from st hN j (by omega)
  rw [onMain_doneOrSame (hd j (Nat.le_refl j)), finishAttested_onMain]

/-- The waiting rejoin spares `T`: `T` implements, or its work is not rejected, its join is current and its own
evidence is not stale. Since LEGION's decision of 2026-12-19 02:28:59Z the waiting rejoin takes a task on main too
(the 20:16Z form; main's `workflow/attestation.go:718` reads no own pull request), so a task on main moves on only
where the rejoin spares it: `MovesOn`'s second conjunct. -/
def RejoinSpares (s : State) (T : Task) : Prop :=
  ¬ (implements T = false ∧ (WorkRejected s T ∨ joinedCurrent s.tasks T = false ∨ ownEvidenceStale s T = true))

instance (s : State) (T : Task) : Decidable (RejoinSpares s T) := by unfold RejoinSpares; infer_instance

/-- A task on main that waits for attestation where its work stands, and that the waiting rejoin spares, moves on by
the rule. Without the spare it is false: `Faults/MainGateStalls.lean`'s `old_moves_false` at `stuck`. -/
theorem movesOn_of_onMain {s : State} {T : Task} (hm : onMain T = true) (hw : WaitsSettled s T)
    (hk : RejoinSpares s T) : SettleAttest.MovesOn s T :=
  ⟨hw, hk, fun _ h => by rw [hm] at h; exact absurd h (by decide)⟩

/-- **Its next move, in one pass of the settle**: from every stepping with distinct task ids on a plan that attests and
a tree that does not linger, every task on main that waits for attestation where its work stands and its join is ready
(`WaitsSettled`), and that the waiting rejoin spares (`RejoinSpares`), is moved on: its step ends with its row's claim
and record (`EndsStep`), and it leaves its place as the move on does (`MovedOn`). The rule before it held such a task
at its gate while another task was not done. -/
theorem pass_moves_on_main (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∃ m, (settlePass st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      onMain (st.s.tasks.getD j default) = true → WaitsSettled st.s (st.s.tasks.getD j default) →
      RejoinSpares st.s (st.s.tasks.getD j default) →
      EndsStep st.s (st.s.tasks.getD j default) m ∧
        MovedOn st j ((settlePass st).s.tasks.getD j default) (st.effects ++ m) := by
  obtain ⟨m, hm, hR⟩ := settle_rule st hN ha hlin
  refine ⟨m, hm, fun j hj hmain hw hk => ?_⟩
  have hg : GateOpensAt (settleAt st j) j := by
    unfold GateOpensAt GateOpen
    exact Or.inl ((finishAttested_onMain _ j).trans ((settleAt_onMain st hN j hj).trans hmain))
  exact (hR j hj).2.2.1 (movesOn_of_onMain hmain hw hk) (Or.inr hg)

/-- **Its next move, in the whole settle**: the settle of the attestations ends the step of every such task of its
input whose join the rerun of the done attesters leaves ready. Each pass of the settle is the rerun, then `settlePass`
(`settlePassDone`, LEGION 2026-12-18 15:08Z), and the rerun can take a need of the task (a done tester holding stale
evidence), whose join is then not ready: the pass skips it. `StaleEvidence.settle_waits_on_rerun_need` states that case:
the settle leaves the need running and waiting for its join, and the task waiting on it. A task the waiting rejoin
takes is rejoined instead (LEGION 2026-12-19 02:28:59Z, `RejoinSpares`). -/
theorem settle_moves_on_main (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∃ m, (settleAttestations st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      onMain (st.s.tasks.getD j default) = true → WaitsSettled st.s (st.s.tasks.getD j default) →
      RejoinSpares st.s (st.s.tasks.getD j default) → JoinReady (rerunDone st).s (st.s.tasks.getD j default) →
      EndsStep st.s (st.s.tasks.getD j default) m := by
  obtain ⟨-, hs0, m0, hm0, -⟩ := RerunDone.rerunDone_tasks st hN (by simp [ha, hlin])
  have hN' : ((rerunDone st).s.tasks.map (·.id)).Nodup := by rw [RerunDone.rerunDone_ids]; exact hN
  have hrows : (rerunDone st).s.rows = st.s.rows := by
    have h := congrArg State.rows hs0
    exact h
  have ha' : (rerunDone st).s.attests = true := (RerunDone.rerunDone_attests st).trans ha
  have hl' : (rerunDone st).s.lingers = false := (RerunDone.rerunDone_lingers st).trans hlin
  have hlen : (rerunDone st).s.tasks.length = st.s.tasks.length := length_of_ids (RerunDone.rerunDone_ids st)
  have hT : ∀ j, (st.s.tasks.getD j default).state = TaskRunning →
      (rerunDone st).s.tasks.getD j default = st.s.tasks.getD j default := fun j hs => by
    rcases RerunDone.rerunDone_task st hN j with h | ⟨hr, -, -⟩
    · exact h
    · have := ((RerunDone.rerunsDone_iff _ _).mp hr).1
      rw [hs] at this
      exact absurd this (by decide)
  obtain ⟨m1, hm1, hR⟩ := pass_moves_on_main (rerunDone st) hN' ha' hl'
  -- `EndsStep` reads the task's row, which the rerun keeps
  have hE : ∀ (T : Task) (l : List Effect), EndsStep (rerunDone st).s T l → EndsStep st.s T l := fun T l h => by
    unfold EndsStep stepRow at h ⊢
    rw [hrows] at h
    exact h
  have hR' : ∀ j, j < st.s.tasks.length → onMain (st.s.tasks.getD j default) = true →
      WaitsSettled st.s (st.s.tasks.getD j default) → RejoinSpares st.s (st.s.tasks.getD j default) →
      JoinReady (rerunDone st).s (st.s.tasks.getD j default) →
      EndsStep st.s (st.s.tasks.getD j default) m1 := fun j hj hmain hw hk hr => by
    have hTj := hT j hw.1
    have hw' : WaitsSettled (rerunDone st).s ((rerunDone st).s.tasks.getD j default) := by
      rw [hTj]
      refine ⟨hw.1, hw.2.1, hr, hw.2.2.2.1, ?_⟩
      have := hw.2.2.2.2
      unfold WorkStandsDoc stepRow at this ⊢
      rw [hrows]
      exact this
    -- the rejoin reads the task's row, its join and its own evidence, which the rerun keeps where the join is ready
    have hk' : RejoinSpares (rerunDone st).s ((rerunDone st).s.tasks.getD j default) := by
      rw [hTj]
      rintro ⟨hi, hr'⟩
      refine hk ⟨hi, ?_⟩
      rcases hr' with h1 | h1 | h1
      · left
        unfold WorkRejected stepRow at h1 ⊢
        rw [hrows] at h1
        exact h1
      · right; left
        rw [← RejoinMono.joinedCurrent_rej (RerunDone.rerunDone_rej st hN).tasks _ hr]
        exact h1
      · right; right
        rw [← RejoinMono.ownEvidenceStale_rej (RerunDone.rerunDone_rej st hN)]
        exact h1
    have h := (hR j (by rw [hlen]; exact hj) (by rw [hTj]; exact hmain) hw' hk').1
    rw [hTj] at h
    exact hE _ _ h
  obtain ⟨k, -, hS, -, hfix⟩ := SettleFixpoint.settle_repeats st hN
  cases k with
  | zero =>
    have hfix' : settlePassDone st = st := hfix
    have he : (settlePass (rerunDone st)).effects = st.effects := congrArg Stepping.effects hfix'
    refine ⟨m0 ++ m1, ?_, fun j hj hmain hw hk hr => ?_⟩
    · rw [hS]
      show st.effects = _
      rw [← List.append_assoc, ← hm0, ← hm1, he]
    · obtain ⟨f, hf, hf'⟩ := hR' j hj hmain hw hk hr
      exact ⟨f, List.mem_append_right _ hf, hf'⟩
  | succ k =>
    obtain ⟨m2, hm2⟩ := StaleEvidence.passes_effects k (settlePassDone st) (RerunDone.passDone_ids st hN)
    refine ⟨m0 ++ (m1 ++ m2), ?_, fun j hj hmain hw hk hr => ?_⟩
    · rw [hS]
      show (SettleRepeat.passes k (settlePassDone st)).effects = _
      rw [hm2]
      show (settlePass (rerunDone st)).effects ++ m2 = _
      rw [hm1, hm0, List.append_assoc, List.append_assoc]
    · obtain ⟨f, hf, hf'⟩ := hR' j hj hmain hw hk hr
      exact ⟨f, List.mem_append_right _ (List.mem_append_left _ hf), hf'⟩

/-! ## The axioms check -/

/-- info: 'Workflow.MainGate.mergeAttested_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mergeAttested_on_main
/-- info: 'Workflow.MainGate.standsMerged_of_onMain' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms standsMerged_of_onMain
/-- info: 'Workflow.MainGate.on_main_never_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms on_main_never_waits
/-- info: 'Workflow.MainGate.on_main_gate_takes_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms on_main_gate_takes_merge
/-- info: 'Workflow.MainGate.settleAt_onMain' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleAt_onMain
/-- info: 'Workflow.MainGate.pass_moves_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_moves_on_main
/-- info: 'Workflow.MainGate.settle_moves_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_moves_on_main

end MainGate

end Workflow
